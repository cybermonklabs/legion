package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ownWriteIssue is the issue these tests write the status of.
const ownWriteIssue = "LEGION-208"

// ownWriteRig applies facts of ownWriteIssue through ApplyFact, each under an id of its own, to a
// handler that keeps every fact it is given, and reads the rows of the daemon's fenced status
// writes (own_write_askers) the store holds of the issue.
type ownWriteRig struct {
	t     *testing.T
	pool  *store.Pool
	seen  []DispatchIssue
	facts int
}

func newOwnWriteRig(t *testing.T) *ownWriteRig {
	t.Helper()
	return &ownWriteRig{t: t, pool: testpg.ForProject(migratedPool(t)).(*store.Pool)}
}

// record records write before its Dispatch write goes, as its writer does
// (record.Store.RecordOwnWriteAsker), and fails the test unless it was recorded.
func (r *ownWriteRig) record(write record.OwnWriteAsker) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, write)
		if err == nil && !recorded {
			r.t.Fatalf("the write %+v was not recorded: a row stands at its reading", write)
		}
		return err
	}); err != nil {
		r.t.Fatalf("record the write %+v: %v", write, err)
	}
}

// apply applies fact and answers the issue fact the handlers were given in its place, failing the
// test where they were given none.
func (r *ownWriteRig) apply(fact Fact) DispatchIssue {
	r.t.Helper()
	r.facts++
	before := len(r.seen)
	if _, err := ApplyFact(context.Background(), r.pool, "dispatch", fmt.Sprintf("own-write-%d", r.facts), fact, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		r.seen = append(r.seen, fact.(DispatchIssue))
		return Result{}, nil
	})); err != nil {
		r.t.Fatalf("apply %+v: %v", fact, err)
	}
	if len(r.seen) != before+1 {
		r.t.Fatalf("the handlers were given %d facts for %+v, want one", len(r.seen)-before, fact)
	}
	return r.seen[len(r.seen)-1]
}

// rows is each row the store holds of the issue, by its reading, as its reading, status, requester
// and person.
func (r *ownWriteRig) rows() []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select row(reading_seq, status, requester, person)::text from own_write_askers where issue = $1 order by reading_seq`, ownWriteIssue)
	if err != nil {
		r.t.Fatalf("read the rows of %s: %v", ownWriteIssue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the rows of %s: %v", ownWriteIssue, err)
	}
	return held
}

// routeWrite is a route's status write of the issue to status at reading, asked by requester and
// person, under a key of its own.
func routeWrite(reading int64, status string, requester claim.Role, person string) record.OwnWriteAsker {
	return record.OwnWriteAsker{Issue: ownWriteIssue, ReadingSeq: reading, Status: status, Requester: requester, Person: person,
		Operation: "legion:set_status:" + ownWriteIssue + ":" + string(requester) + person}
}

// daemonWrite is the daemon's own status write of the issue to status at reading, which no caller
// asked for, as an outbox row records it.
func daemonWrite(reading int64, status string) record.OwnWriteAsker {
	return record.OwnWriteAsker{Issue: ownWriteIssue, ReadingSeq: reading, Status: status, Operation: "legion:outbox:9"}
}

// echoOf is the event the daemon's own status write of the issue to status makes at seq, as the
// Dispatch consumer decodes it: the daemon's own actor, and no asker.
func echoOf(seq int64, status string) DispatchIssue {
	return DispatchIssue{Key: ownWriteIssue, Seq: seq, Type: "issue.updated", Status: status, DaemonActor: true, ResolvedRepo: "acme/widgets"}
}

// A real event of an issue takes every row of the daemon's fenced status writes below its sequence,
// and takes the asker of the newest of them, at or past the newest issue fact the daemon applied,
// only where the event is that write's: the daemon's own, written by no person and no session, at
// the row's status, carrying no asker of its own, and the row names a caller who asked. It then
// takes that asker as the route's own fact names it (OwnStatusWrite): Requester, PersonActor where
// a person asked, and StatusMoveSeq at the event's own sequence. Each row is the rule's case:
//
//   - the echo of a route's write, applied before the route's own fact, at the sequence after its
//     reading, and at a sequence a reopen's restored asks pushed further, takes the route's asker;
//   - a person's move, a session's, and the daemon's own write of another status take nothing;
//   - after a controller's write that did not land, a person's approval and the hand-over it queued,
//     whose row the outbox recorded at the approval's sequence, the hand-over's event takes nothing:
//     its own row, which names no asker, is the newest below it;
//   - a later route's write past an earlier one that did not land takes the later one's asker;
//   - an echo whose row is older than the newest issue fact the daemon applied takes nothing, since
//     an event past that row already settled its write.
//
// In the two rows after a write that did not land, nothing under the fact lock tells that it did
// not: the event first waits (PendingOwnWrite) and changes nothing, and the issue's event log,
// which holds no event of that write's, settles it (SettleOwnWrites), as the daemon's preparation
// of the event does. A person's move, a session's and another status right after a write's
// reading need no log: that write's events would have begun there.
//
// The negative controls: without the hand-over's row, the rule of the release before, the hand-over
// would take the controller's asker; without the check of the applied sequence the stale row's
// asker would reach the echo.
func TestAnEventTakesTheAskerOfTheWriteItIsTheEventOf(t *testing.T) {
	t.Parallel()
	type want struct {
		requester claim.Role
		person    string
		move      bool
	}
	for _, tc := range []struct {
		name    string
		rows    []record.OwnWriteAsker
		applied int64
		fact    DispatchIssue
		// log is the issue facts of the event log after the earliest row's reading, the event
		// itself among them, where the event must wait for the log to settle an earlier write.
		log  []DispatchIssue
		want want
	}{
		{name: "the echo of the controller's write at the sequence after its reading", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, "")},
			fact: echoOf(5, "todo"), want: want{requester: claim.RoleController, move: true}},
		{name: "the echo of a reopen whose restored asks took the sequences before its own", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, "")},
			fact: echoOf(7, "todo"), want: want{requester: claim.RoleController, move: true}},
		{name: "the echo of the operator's write", rows: []record.OwnWriteAsker{routeWrite(4, "todo", record.RequesterPerson, "operator")},
			fact: echoOf(5, "todo"), want: want{requester: record.RequesterPerson, person: "operator", move: true}},
		{name: "the echo of an architect's rerun", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleArchitect, "")},
			fact: echoOf(5, "todo"), want: want{requester: claim.RoleArchitect, move: true}},
		{name: "a person's own move", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, "")},
			fact: DispatchIssue{Key: ownWriteIssue, Seq: 5, Type: "issue.updated", Status: "todo", PersonActor: "a-person"}, want: want{person: "a-person"}},
		{name: "a session's move", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, "")},
			fact: DispatchIssue{Key: ownWriteIssue, Seq: 5, Type: "issue.updated", Status: "todo", ActorSession: "ses-elsewhere"}},
		{name: "the daemon's own write of another status", rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, "")},
			fact: echoOf(5, "backlog")},
		{name: "the hand-over after a failed controller write and a person's approval",
			rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, ""), daemonWrite(5, "todo")}, fact: echoOf(6, "todo"),
			log: []DispatchIssue{echoOf(6, "todo")}},
		{name: "a later route's write past an earlier one that did not land",
			rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleController, ""), routeWrite(6, "todo", claim.RoleArchitect, "")},
			fact: echoOf(7, "todo"), log: []DispatchIssue{echoOf(7, "todo")}, want: want{requester: claim.RoleArchitect, move: true}},
		{name: "an echo below the newest issue fact the daemon applied", rows: []record.OwnWriteAsker{routeWrite(3, "todo", claim.RoleController, "")},
			applied: 6, fact: echoOf(5, "todo")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnWriteRig(t)
			if tc.applied > 0 {
				if _, err := rig.pool.Exec(t.Context(), `insert into dispatch_issues (key, project, status, dispatch_seq, applied_seq) values ($1, 'LEGION', 'todo', $2, $2)`,
					ownWriteIssue, tc.applied); err != nil {
					t.Fatalf("stand the copy of %s at its applied sequence %d: %v", ownWriteIssue, tc.applied, err)
				}
			}
			for _, row := range tc.rows {
				rig.record(row)
			}
			if tc.log != nil {
				rows := rig.rows()
				_, err := ApplyFact(t.Context(), rig.pool, "dispatch", "before-the-log", tc.fact, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
					t.Fatalf("the handlers were given %+v before the log settled an earlier write, want nothing", fact)
					return Result{}, nil
				}))
				var later *RetryLater
				if !errors.As(err, &later) || !later.Waiting {
					t.Fatalf("applying the event before the log settled an earlier write = %v, want a RetryLater that is Waiting", err)
				}
				if got := rig.rows(); !slices.Equal(got, rows) {
					t.Fatalf("the rows after the event waited = %q, want them as they stood, %q", got, rows)
				}
				if err := SettleOwnWrites(t.Context(), rig.pool, ownWriteIssue, 0, tc.log, tc.fact.Seq); err != nil {
					t.Fatalf("settle the rows from the log: %v", err)
				}
			}
			got := rig.apply(tc.fact)
			moved := got.StatusMoveSeq != 0
			if got.Requester != tc.want.requester || got.PersonActor != tc.want.person || moved != tc.want.move || moved && got.StatusMoveSeq != got.Seq {
				t.Fatalf("the handlers were given %+v, want the asker %q, the person %q and a move proved at its own sequence %t", got, tc.want.requester, tc.want.person, tc.want.move)
			}
			if left := rig.rows(); len(left) != 0 {
				t.Fatalf("the rows of %s after the event at %d = %q, want none: every row below it goes", ownWriteIssue, tc.fact.Seq, left)
			}
		})
	}
}

// An echo that takes its route's asker is the route's own fact as the handlers read it: the asker,
// the person, StatusMoveSeq and the daemon's own actor of OwnStatusWrite for the same write, so its
// status is a move even where the record already shows Dispatch at that status. Applied first, the
// route's own fact takes the row, and the echo after it, at the same sequence, takes nothing.
func TestAnEchoThatTakesItsAskerIsTheRoutesOwnFact(t *testing.T) {
	t.Parallel()
	written := dispatch.Issue{Key: ownWriteIssue, Status: "todo", LastSeq: 5, ResolvedRepo: "acme/widgets"}
	own := OwnStatusWrite(written, record.RequesterPerson, "operator")

	rig := newOwnWriteRig(t)
	rig.record(routeWrite(4, "todo", record.RequesterPerson, "operator"))
	echo := rig.apply(echoOf(5, "todo"))
	if echo.Requester != own.Requester || echo.PersonActor != own.PersonActor || echo.StatusMoveSeq != own.StatusMoveSeq || echo.DaemonActor != own.DaemonActor ||
		echo.Seq != own.Seq || echo.Status != own.Status {
		t.Fatalf("the echo reached the handlers as %+v, want the asker, person, move, actor, sequence and status of the route's own fact %+v", echo, own)
	}

	rig = newOwnWriteRig(t)
	rig.record(routeWrite(4, "todo", record.RequesterPerson, "operator"))
	if got := rig.apply(own); got.Requester != record.RequesterPerson || got.PersonActor != "operator" {
		t.Fatalf("the route's own fact reached the handlers as %+v, want its own asker", got)
	}
	if left := rig.rows(); len(left) != 0 {
		t.Fatalf("the rows after the route's own fact = %q, want none: it took its write's row", left)
	}
	if got := rig.apply(echoOf(5, "todo")); got.Requester != "" || got.StatusMoveSeq != 0 {
		t.Fatalf("the echo after the route's own fact reached the handlers as %+v, want no asker of a row it no longer finds", got)
	}
}

// An event that would take the asker of a write whose writer, in this daemon's registry, still
// waits on Dispatch's answer is no fact to decide yet: ApplyFact answers a RetryLater that
// is Waiting, the handlers see nothing and every row stands, for the consumer to apply the event
// again. Once the writer has kept Dispatch's answer — the write landed at sequence 5
// (record.Store.LandOwnWriteAsker) — the same event takes the route's asker. A landed sequence
// bounds the write's events: the daemon's own event past it is no event of that write. Until the
// write's own event at its landed sequence applies, that later event waits, since it would pass
// over the event that says who asked (PendingOwnWrite); after it, the later event takes no asker.
// The registration belongs to the rig's pool and ends with the test however the test ends.
func TestAnEventOfAWriteInFlightWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newOwnWriteRig(t)
	write := routeWrite(4, "todo", claim.RoleController, "")
	rig.record(write)
	done := rig.pool.InFlight().Begin(write.Operation)
	t.Cleanup(done)
	_, err := ApplyFact(context.Background(), rig.pool, "dispatch", "in-flight-echo", echoOf(5, "todo"), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		t.Fatalf("the handlers were given %+v while its write was in flight, want nothing", fact)
		return Result{}, nil
	}))
	var later *RetryLater
	if !errors.As(err, &later) || !later.Waiting {
		t.Fatalf("applying the event of a write in flight = %v, want a RetryLater that is Waiting", err)
	}
	if got, want := rig.rows(), []string{`(4,todo,controller,"")`}; !slices.Equal(got, want) {
		t.Fatalf("the rows after the event waited = %q, want the route's as it stood, %q", got, want)
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().LandOwnWriteAsker(ctx, tx, write, 5)
	}); err != nil {
		t.Fatalf("keep the landed sequence of the write: %v", err)
	}
	done()
	if got := rig.apply(echoOf(5, "todo")); got.Requester != claim.RoleController || got.StatusMoveSeq != got.Seq {
		t.Fatalf("the event once its write landed reached the handlers as %+v, want the controller's asker and its move", got)
	}

	rig = newOwnWriteRig(t)
	rig.record(write)
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().LandOwnWriteAsker(ctx, tx, write, 5)
	}); err != nil {
		t.Fatalf("keep the landed sequence of the write: %v", err)
	}
	_, err = ApplyFact(context.Background(), rig.pool, "dispatch", "past-the-landed-write", echoOf(6, "todo"), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		t.Fatalf("the handlers were given %+v before the write's own event, want nothing", fact)
		return Result{}, nil
	}))
	if !errors.As(err, &later) || !later.Waiting {
		t.Fatalf("the daemon's event past the write's landed sequence, before the write's own event = %v, want a RetryLater that is Waiting", err)
	}
	if got := rig.apply(echoOf(5, "todo")); got.Requester != claim.RoleController || got.StatusMoveSeq != got.Seq {
		t.Fatalf("the write's own event reached the handlers as %+v, want the controller's asker and its move", got)
	}
	if got := rig.apply(echoOf(6, "todo")); got.Requester != "" || got.StatusMoveSeq != 0 {
		t.Fatalf("the daemon's event past the write's landed sequence reached the handlers as %+v, want no asker", got)
	}
	if left := rig.rows(); len(left) != 0 {
		t.Fatalf("the rows after the event = %q, want none", left)
	}
}

// The same operation id in two daemons cannot hold up the other daemon's event or replace its
// requester. The held daemon still waits, with its row intact, until its own writer releases it.
// An embedded *store.Pool retains the registry capability used by ApplyFact.
func TestAnInFlightWriteBelongsOnlyToItsDaemonPool(t *testing.T) {
	t.Parallel()
	a, b := newOwnWriteRig(t), newOwnWriteRig(t)
	first := routeWrite(4, "todo", claim.RoleController, "")
	second := routeWrite(4, "todo", record.RequesterPerson, "operator")
	first.Operation, second.Operation = "legion:set_status:"+ownWriteIssue, "legion:set_status:"+ownWriteIssue
	a.record(first)
	b.record(second)
	before := a.rows()
	done := a.pool.InFlight().Begin(first.Operation)
	t.Cleanup(done)

	var got *DispatchIssue
	pool := struct{ *store.Pool }{b.pool}
	_, err := ApplyFact(t.Context(), pool, "dispatch", "pool-isolation", echoOf(5, "todo"), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		issue := fact.(DispatchIssue)
		got = &issue
		return Result{}, nil
	}))
	if err != nil {
		t.Fatalf("pool B's event was blocked by pool A's in-flight write: %v", err)
	}
	if got == nil || got.Requester != second.Requester || got.PersonActor != second.Person || got.StatusMoveSeq != got.Seq || !got.DaemonActor {
		t.Fatalf("pool B's event = %+v, want its operator requester and status move, not pool A's controller", got)
	}
	if rows := b.rows(); len(rows) != 0 {
		t.Fatalf("pool B's event left rows %q, want its write's row taken", rows)
	}
	if !a.pool.InFlight().Active(first.Operation) || b.pool.InFlight().Active(second.Operation) {
		t.Fatal("pool B's event changed pool A's hold or made pool B's operation active")
	}
	_, err = ApplyFact(t.Context(), a.pool, "dispatch", "pool-isolation", echoOf(5, "todo"), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		t.Fatalf("pool A's handlers received %+v while its own writer was held", fact)
		return Result{}, nil
	}))
	var later *RetryLater
	if !errors.As(err, &later) || !later.Waiting {
		t.Fatalf("pool A's held event = %v, want a RetryLater that is Waiting", err)
	}
	if rows := a.rows(); !slices.Equal(rows, before) {
		t.Fatalf("pool A's held row = %q, want unchanged %q", rows, before)
	}
	done()
	if got := a.apply(echoOf(5, "todo")); got.Requester != first.Requester || got.PersonActor != "" || got.StatusMoveSeq != got.Seq {
		t.Fatalf("pool A's released event = %+v, want its own controller requester and status move", got)
	}
}

// The event log settles each row of a status write a caller asked for whose writer never learned
// how it ended (SettleOwnWrites), by the first issue fact past the row's reading: the write landed
// where that fact is the daemon's own write of the row's status before the next row's reading, its
// restored asks coming first; it never landed where that fact is another's, another status's, or
// past the next writer's reading, or where the log holds an event past the reading and no issue
// fact. A row with nothing past its reading, one whose writer still waits on Dispatch, one that
// knows its landed sequence, a row read before the log, and the daemon's own rows stand.
func TestTheEventLogSettlesAWriteWhoseOutcomeItsWriterNeverLearned(t *testing.T) {
	t.Parallel()
	controller := routeWrite(4, "todo", claim.RoleController, "")
	personsMove := DispatchIssue{Key: ownWriteIssue, Seq: 6, Type: "issue.updated", Status: "todo", PersonActor: "a-person"}
	const kept = `(4,todo,controller,"")`
	for _, tc := range []struct {
		name     string
		rows     []record.OwnWriteAsker
		landed   int64
		inFlight bool
		from     int64
		log      []DispatchIssue
		last     int64
		want     []string
	}{
		{name: "its own event right after its reading", rows: []record.OwnWriteAsker{controller}, log: []DispatchIssue{echoOf(5, "todo")}, last: 5, want: []string{kept}},
		{name: "its own event after the asks it restored", rows: []record.OwnWriteAsker{controller}, log: []DispatchIssue{echoOf(7, "todo")}, last: 7, want: []string{kept}},
		{name: "a person's move first", rows: []record.OwnWriteAsker{controller}, log: []DispatchIssue{personsMove}, last: 6},
		{name: "the daemon's write of another status first", rows: []record.OwnWriteAsker{controller}, log: []DispatchIssue{echoOf(5, "backlog")}, last: 5},
		{name: "its status past the next writer's reading", rows: []record.OwnWriteAsker{controller, routeWrite(6, "todo", claim.RoleArchitect, "")},
			log: []DispatchIssue{echoOf(7, "todo")}, last: 7, want: []string{`(6,todo,architect,"")`}},
		{name: "an event past the reading and no issue fact", rows: []record.OwnWriteAsker{controller}, last: 5},
		{name: "nothing past the reading", rows: []record.OwnWriteAsker{controller}, last: 4, want: []string{kept}},
		{name: "a writer that still waits on Dispatch", rows: []record.OwnWriteAsker{controller}, inFlight: true, log: []DispatchIssue{personsMove}, last: 6,
			want: []string{kept}},
		{name: "a write that knows where it landed", rows: []record.OwnWriteAsker{controller}, landed: 5, log: []DispatchIssue{personsMove}, last: 6,
			want: []string{kept}},
		{name: "a row read before the log", rows: []record.OwnWriteAsker{controller}, from: 5, log: []DispatchIssue{personsMove}, last: 6, want: []string{kept}},
		{name: "the daemon's own write", rows: []record.OwnWriteAsker{daemonWrite(4, "todo")}, log: []DispatchIssue{personsMove}, last: 6,
			want: []string{`(4,todo,"","")`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnWriteRig(t)
			for _, row := range tc.rows {
				rig.record(row)
				if tc.landed > 0 {
					if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
						return record.NewStore().LandOwnWriteAsker(ctx, tx, row, tc.landed)
					}); err != nil {
						t.Fatalf("keep the landed sequence of %+v: %v", row, err)
					}
				}
				if tc.inFlight {
					t.Cleanup(rig.pool.InFlight().Begin(row.Operation))
				}
			}
			if err := SettleOwnWrites(t.Context(), rig.pool, ownWriteIssue, tc.from, tc.log, tc.last); err != nil {
				t.Fatalf("settle the rows: %v", err)
			}
			if got := rig.rows(); !slices.Equal(got, tc.want) {
				t.Fatalf("the rows the log left = %q, want %q", got, tc.want)
			}
		})
	}
}

// A view, an Observed fact prepared in place of no event (release_children's view of a child
// Dispatch already showed todo, a turn's re-read), is no event: applied to an issue the workflow does
// not record, it takes no row, and the echo of the route's write that comes after it still takes
// the route's asker. A view prepared in place of an event takes the rows below that event: once
// the issue is recorded, that event, the route's echo, reaches the handlers with the route's asker.
// The negative control is the release before, which took the rows below the view's settled
// sequence, so the echo after the plain view took nothing.
func TestAViewTakesNoAskerAndLeavesItToTheEcho(t *testing.T) {
	t.Parallel()
	t.Run("a plain view of an issue the workflow does not record", func(t *testing.T) {
		t.Parallel()
		rig := newOwnWriteRig(t)
		rig.record(routeWrite(4, "todo", claim.RoleController, ""))
		view := rig.apply(DispatchIssue{Key: ownWriteIssue, Seq: 6, Status: "todo", ResolvedRepo: "acme/widgets", Observed: true})
		if view.Requester != "" || view.Observed {
			t.Fatalf("the view reached the handlers as %+v, want a plain observation with no asker", view)
		}
		if got, want := rig.rows(), []string{`(4,todo,controller,"")`}; !slices.Equal(got, want) {
			t.Fatalf("the rows after the view = %q, want the route's as it stood, %q", got, want)
		}
		if got := rig.apply(echoOf(5, "todo")); got.Requester != claim.RoleController || got.StatusMoveSeq != got.Seq {
			t.Fatalf("the echo after the view reached the handlers as %+v, want the controller's asker", got)
		}
	})
	t.Run("the consumer's view of a recorded issue in place of the echo", func(t *testing.T) {
		t.Parallel()
		rig := newOwnWriteRig(t)
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutStanding(ctx, tx, record.Issue{Key: ownWriteIssue, Tree: ownWriteIssue, Project: "LEGION", Title: "root", Phase: phase.Admitted,
				Generation: 1, Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, record.PhaseCopy{Phase: phase.Admitted})
		}); err != nil {
			t.Fatalf("record %s: %v", ownWriteIssue, err)
		}
		rig.record(routeWrite(4, "todo", claim.RoleController, ""))
		echo := echoOf(5, "todo")
		got := rig.apply(DispatchIssue{Key: ownWriteIssue, Seq: 6, Status: "todo", ResolvedRepo: "acme/widgets", Observed: true, Delivered: &echo})
		if got.Seq != 5 || got.Requester != claim.RoleController || got.StatusMoveSeq != got.Seq {
			t.Fatalf("the view in place of the echo reached the handlers as %+v, want the echo at 5 with the controller's asker", got)
		}
		if left := rig.rows(); len(left) != 0 {
			t.Fatalf("the rows after the echo = %q, want none", left)
		}
	})
}

// A listing at exactly the reading of a write a caller asked for passes over no event of that
// write: where the write lands, its events begin past its reading, so past the listing. That write
// does not hold the listing (PendingOwnWriteThrough answers nothing), the listing's actorless view
// takes no row, and the write's event, which comes after the listing, still takes the caller's
// asker. Every write whose event may lie at or below the listing still holds it: the same write
// under a listing one past its reading, where its event may be, and an earlier write that did not
// settle under a listing at a later write's reading. Those two are the negative controls: before
// this boundary, the listing at the write's own reading was held as they are.
func TestAListingAtAWritesOwnReadingIsNotHeldByThatWrite(t *testing.T) {
	t.Parallel()
	controller := routeWrite(6, "todo", claim.RoleController, "")
	for _, tc := range []struct {
		name    string
		rows    []record.OwnWriteAsker
		through int64
		// held is the reading of the write the listing waits for, 0 for none.
		held int64
	}{
		{name: "a listing at the write's own reading", rows: []record.OwnWriteAsker{controller}, through: 6},
		{name: "a listing one past the write's reading", rows: []record.OwnWriteAsker{controller}, through: 7, held: 6},
		{name: "an earlier unsettled write below a listing at a later write's reading",
			rows: []record.OwnWriteAsker{routeWrite(4, "todo", claim.RoleArchitect, ""), controller}, through: 6, held: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnWriteRig(t)
			for _, row := range tc.rows {
				rig.record(row)
			}
			var pending *OwnWritePending
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				pending, err = PendingOwnWriteThrough(ctx, tx, rig.pool.InFlight(), ownWriteIssue, tc.through)
				return err
			}); err != nil {
				t.Fatalf("read the writes a listing at %d would pass over: %v", tc.through, err)
			}
			var held int64
			if pending != nil {
				held = pending.Row.ReadingSeq
			}
			if held != tc.held {
				t.Fatalf("the listing at %d is held by %+v, want the write read at %d (0 for none)", tc.through, pending, tc.held)
			}
		})
	}
	t.Run("the write's event after a listing at its reading takes its asker", func(t *testing.T) {
		t.Parallel()
		rig := newOwnWriteRig(t)
		rig.record(controller)
		view := rig.apply(DispatchIssue{Key: ownWriteIssue, Seq: 6, Status: "in_progress", ResolvedRepo: "acme/widgets", Observed: true})
		if view.Requester != "" || view.StatusMoveSeq != 0 {
			t.Fatalf("the listing's view reached the handlers as %+v, want no asker", view)
		}
		if got, want := rig.rows(), []string{`(6,todo,controller,"")`}; !slices.Equal(got, want) {
			t.Fatalf("the rows after the listing's view = %q, want the controller's as it stood, %q", got, want)
		}
		if echo := rig.apply(echoOf(7, "todo")); echo.Requester != claim.RoleController || echo.StatusMoveSeq != echo.Seq {
			t.Fatalf("the write's event after the listing reached the handlers as %+v, want the controller's asker and its move", echo)
		}
		if left := rig.rows(); len(left) != 0 {
			t.Fatalf("the rows after the write's event = %q, want none", left)
		}
	})
}

// WriteOwnStatus records a write's row at read committed, whatever level the database gives a
// transaction that names none (default_transaction_isolation): the record reads the row its insert
// waited on in a statement after the insert, which sees that row only with a snapshot of its own,
// and at repeatable read the insert fails to serialize once the row it waited on commits. Here
// every transaction that names no level runs at repeatable read; the same write's row is recorded
// and held uncommitted, the write's record waits on it, and once it commits the write is sent under
// that row, which this call did not record.
func TestAWriteRecordsItsRowAtReadCommittedWhateverTheDatabasesDefault(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	base := migratedPool(t)
	config := base.Config()
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool whose transactions default to repeatable read: %v", err)
	}
	t.Cleanup(raw.Close)
	var level string
	if err := raw.QueryRow(ctx, `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("the pool's transactions run at %q, %v; want repeatable read, or this test proves nothing", level, err)
	}

	first := routeWrite(4, "todo", claim.RoleController, "")
	second := first
	second.Operation += ":again"
	holder, err := base.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first write's record: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	var pid int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the first write's backend: %v", err)
	}
	if _, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, holder, first); err != nil || !recorded {
		t.Fatalf("record the first write = %t, %v; want it recorded", recorded, err)
	}

	type sent struct {
		row      record.OwnWriteAsker
		recorded bool
	}
	sends := make(chan sent, 1)
	done := make(chan error, 1)
	go func() {
		done <- WriteOwnStatus(ctx, store.NewPool(raw), record.NewStore(), OwnWrite{Asker: second, RetakesSameWrite: true,
			Send: func(row record.OwnWriteAsker, recorded bool) (bool, error) {
				sends <- sent{row: row, recorded: recorded}
				return false, nil
			}})
	}()
	testwait.Eventually(t, "the second write's record to wait on the first's uncommitted row", func() bool {
		var waiting bool
		err := base.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`,
			pid).Scan(&waiting)
		return err == nil && waiting
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the first write's row: %v", err)
	}
	if err := testwait.Receive(t, "the second write's answer", done); err != nil {
		t.Fatalf("the second write = %v, want it sent under the first write's row", err)
	}
	select {
	case got := <-sends:
		if got.recorded || got.row != first {
			t.Fatalf("the second write was sent under %+v, recorded %t; want the first write's row %+v, which it did not record", got.row, got.recorded, first)
		}
	default:
		t.Fatal("the second write answered nil and sent nothing")
	}
}
