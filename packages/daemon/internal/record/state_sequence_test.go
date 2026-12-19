package record

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stateRun is the run id the state rows of these tests carry.
const stateRun = "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40"

// stateQuerier is what stateRowsOf reads through: the pool, which sees every committed row, or a
// transaction, which sees its own rows before they commit as well.
type stateQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// stateRowsOf is every state row of project that q sees, by sequence; a row that has not taken
// its sequence yet comes last.
func stateRowsOf(t *testing.T, q stateQuerier, project string) []OutboxRow {
	t.Helper()
	rows, err := q.Query(context.Background(), "select "+outboxColumns+` from outbox
		where issue = $1 and kind = any($2) order by state_seq, id`, project, stateKindNames)
	if err != nil {
		t.Fatalf("read the state rows of %s: %v", project, err)
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			t.Fatalf("read a state row of %s: %v", project, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the state rows of %s: %v", project, err)
	}
	return out
}

// stateLabels names each row by what it reports, read back through the outbox's own decoder: the
// issue of a state change, and the kind of any other state row.
func stateLabels(t *testing.T, rows []OutboxRow) []string {
	t.Helper()
	labels := make([]string, 0, len(rows))
	for _, row := range rows {
		payload, err := DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode state row %d: %v", row.ID, err)
		}
		if change, ok := payload.(StateChange); ok {
			labels = append(labels, change.Issue)
			continue
		}
		labels = append(labels, string(row.Kind))
	}
	return labels
}

// stateSeqs is the sequence of each row.
func stateSeqs(rows []OutboxRow) []int64 {
	seqs := make([]int64, 0, len(rows))
	for _, row := range rows {
		seqs = append(seqs, row.StateSeq)
	}
	return seqs
}

// stateChangeRow is a state change of project that moves issue's phase, queued as the workflow
// queues any payload (NewOutboxRow) with the bare project key as its issue, due at at.
func stateChangeRow(t *testing.T, project, issue string, at time.Time) OutboxRow {
	t.Helper()
	payload := StateChange{Project: project, Run: stateRun, Issue: issue, Changes: []StateFieldChange{
		{Field: StateFieldPhase, Old: json.RawMessage(`null`), New: json.RawMessage(`"planning"`)},
	}}
	row, err := NewOutboxRow(project, payload, at)
	must(t, err)
	return row
}

// stateRowOf is one state row of project of kind, queued as the workflow queues any payload
// (NewOutboxRow) with the bare project key as its issue, due at at: a state change moves the phase
// of the project's issue 1, an admission names a cap of 4 and a boot a Dispatch URL.
func stateRowOf(t *testing.T, project string, kind OutboxKind, at time.Time) OutboxRow {
	t.Helper()
	var payload OutboxPayload
	switch kind {
	case OutboxKindStateChange:
		return stateChangeRow(t, project, project+"-1", at)
	case OutboxKindStateAdmission:
		payload = StateAdmission{Project: project, Run: stateRun, Admission: json.RawMessage(`{"cap":4}`)}
	case OutboxKindStateBoot:
		payload = StateBoot{Project: project, Run: stateRun, Settings: json.RawMessage(`{"dispatch_url":"https://dispatch.example"}`)}
	default:
		t.Fatalf("%s is no state kind", kind)
	}
	row, err := NewOutboxRow(project, payload, at)
	must(t, err)
	return row
}

// stateExcepts is each list of kinds the state lane's list is compared with those kinds left out
// under: none, which is the lane's own kinds; all but one state kind, which leaves each state kind
// alone; and one of the three, which leaves two.
var stateExcepts = [][]OutboxKind{
	nil,
	{OutboxKindStateAdmission, OutboxKindStateBoot},
	{OutboxKindStateChange, OutboxKindStateBoot},
	{OutboxKindStateChange, OutboxKindStateAdmission},
	{OutboxKindStateBoot},
}

// generalDueIDs is the ids of the rows the outbox's general list of one issue's due rows
// (dueRowsOfIssueSQL, which holds every rule of outboxClaimable) offers of project's issue on the
// state lane, less the kinds of except, at at, in id order: the oracle the state lane's list is
// held to.
func generalDueIDs(t *testing.T, tx pgx.Tx, project, issue string, except []OutboxKind, at time.Time) []int64 {
	t.Helper()
	rows, err := tx.Query(context.Background(), string(dueRowsOfIssueSQL), outboxDueArgs(at, append(append([]any{project}, laneArgs(LaneState, except)...), issue)...)...)
	if err != nil {
		t.Fatalf("list the due rows of %s through the general list: %v", issue, err)
	}
	ids, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (int64, error) {
		row, err := scanOutbox(r)
		return row.ID, err
	})
	if err != nil {
		t.Fatalf("read the due rows of %s through the general list: %v", issue, err)
	}
	slices.Sort(ids)
	return ids
}

// requireTheStateListAgrees holds DueRows of project's issue's state lane at at, less each of
// stateExcepts, to at most one row and to the rows the general list offers (generalDueIDs),
// naming step on a failure, and answers what DueRows listed with no kind left out.
func requireTheStateListAgrees(t *testing.T, st *store.Store, step, project, issue string, at time.Time) []OutboxRow {
	t.Helper()
	ctx := context.Background()
	var head []OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		for _, except := range stateExcepts {
			due, err := NewStore().DueRows(ctx, tx, project, issue, LaneState, except, at)
			must(t, err)
			if len(due) > 1 {
				t.Errorf("%s: DueRows(%s, %s, state less %v) = %d rows, want at most the lane's head", step, project, issue, except, len(due))
			}
			got := make([]int64, 0, len(due))
			for _, row := range due {
				got = append(got, row.ID)
			}
			slices.Sort(got)
			if want := generalDueIDs(t, tx, project, issue, except, at); !slices.Equal(got, want) {
				t.Errorf("%s: DueRows(%s, %s, state less %v) = rows %v, want %v, the rows the general list offers", step, project, issue, except, got, want)
			}
			if len(except) == 0 {
				head = due
			}
		}
	})
	return head
}

// A state row takes its sequence, its time and its transaction's id when the transaction that
// queued it commits, from its project's counter row (migration 20261126163320_state_events). So the
// sequence is the order the transactions committed in, whatever order they queued their rows in;
// a transaction that rolls back, or that deleted its own row, takes no step, so the sequence has
// no gap; every row of one transaction shares its time and its transaction; and the time never
// goes backwards, even when the clock does. A transaction whose commit finds the counter row
// locked by another's waits for that commit alone, and then takes the next sequence. The rows are
// queued as the workflow queues any payload (NewOutboxRow, then Enqueue), with the bare project
// key as the issue.
//
// The state lane then runs a project's rows strictly in sequence order (outboxInOrder): DueRows and
// ClaimRow offer only the lowest unfinished state row of the project, a row that fails holds every
// later one until it is published, and neither another project's state rows nor a row of another
// kind carrying the same project key are held by it.
func TestStateEventsTakeTheirSequenceInCommitOrder(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC)
	const project = "LEGION"

	// begin opens a transaction on a connection of its own, which the test commits or rolls back.
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	enqueue := func(tx pgx.Tx, row OutboxRow) {
		t.Helper()
		must(t, records.Enqueue(ctx, tx, row))
	}
	commit := func(tx pgx.Tx) {
		t.Helper()
		must(t, tx.Commit(ctx))
	}
	published := func(project string) StatePublication {
		t.Helper()
		var read StatePublication
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			read, err = records.StatePublication(ctx, tx, project)
			must(t, err)
		})
		return read
	}
	stateSeq := func(project string) int64 {
		t.Helper()
		return published(project).Seq
	}
	committed := func() []OutboxRow {
		t.Helper()
		return stateRowsOf(t, st.Pool(), project)
	}

	if none := published(project); none != (StatePublication{}) {
		t.Fatalf("StatePublication of a project with no state row = %+v, want sequence 0 and no store id", none)
	}

	// Two transactions that commit in the reverse of the order they queued their rows in.
	first, second := begin(), begin()
	enqueue(first, stateChangeRow(t, project, "LEGION-1", now))
	enqueue(second, stateChangeRow(t, project, "LEGION-2", now))
	if own := stateRowsOf(t, first, project); len(own) != 1 || own[0].StateSeq != 0 || !own[0].StateAt.IsZero() || own[0].StateTx != 0 {
		t.Fatalf("the row read inside its own transaction before the commit = %+v, want one row with no sequence, time or transaction yet", own)
	}
	commit(second)
	commit(first)
	rows := committed()
	if got, seqs := stateLabels(t, rows), stateSeqs(rows); !slices.Equal(got, []string{"LEGION-2", "LEGION-1"}) || !slices.Equal(seqs, []int64{1, 2}) {
		t.Fatalf("the committed rows = %v at %v, want LEGION-2 at 1 and LEGION-1 at 2: the sequence is the commit order", got, seqs)
	}
	if rows[0].StateTx == rows[1].StateTx || rows[0].StateTx == 0 {
		t.Fatalf("the two transactions' rows carry transactions %d and %d, want two different ids", rows[0].StateTx, rows[1].StateTx)
	}
	if seq := stateSeq(project); seq != 2 {
		t.Fatalf("StateSeq after two committed rows = %d, want 2", seq)
	}
	t.Logf("the rows queued first and second committed second and first, and took sequences 2 and 1")

	// A rolled-back transaction, and a transaction that deleted the row it queued, take no step.
	rolled := begin()
	enqueue(rolled, stateChangeRow(t, project, "LEGION-3", now))
	must(t, rolled.Rollback(ctx))
	deleted := begin()
	id, err := records.EnqueueID(ctx, deleted, stateChangeRow(t, project, "LEGION-4", now))
	must(t, err)
	if _, err := deleted.Exec(ctx, "delete from outbox where id = $1", id); err != nil {
		t.Fatalf("delete the row inside the transaction that queued it: %v", err)
	}
	commit(deleted)
	if seq := stateSeq(project); seq != 2 {
		t.Fatalf("StateSeq after a rollback and a deleted row = %d, want 2: neither leaves a row, so neither may take a step", seq)
	}
	after := begin()
	enqueue(after, stateChangeRow(t, project, "LEGION-5", now))
	commit(after)
	rows = committed()
	if got, seqs := stateLabels(t, rows), stateSeqs(rows); !slices.Equal(got, []string{"LEGION-2", "LEGION-1", "LEGION-5"}) || !slices.Equal(seqs, []int64{1, 2, 3}) {
		t.Fatalf("the committed rows = %v at %v, want LEGION-5 at 3, the next sequence, with no gap", got, seqs)
	}
	t.Logf("a rollback and a row deleted before its commit left no row and no step")

	// Every row of one transaction shares its time and its transaction, in the order queued.
	together := begin()
	enqueue(together, stateChangeRow(t, project, "LEGION-6", now))
	enqueue(together, stateRowOf(t, project, OutboxKindStateAdmission, now))
	enqueue(together, stateRowOf(t, project, OutboxKindStateBoot, now))
	commit(together)
	rows = committed()
	group := rows[3:]
	if got, seqs := stateLabels(t, group), stateSeqs(group); !slices.Equal(got, []string{"LEGION-6", "state_admission", "state_boot"}) || !slices.Equal(seqs, []int64{4, 5, 6}) {
		t.Fatalf("one transaction's rows = %v at %v, want LEGION-6, the admission and the boot at 4, 5 and 6", got, seqs)
	}
	for _, row := range group[1:] {
		if !row.StateAt.Equal(group[0].StateAt) || row.StateTx != group[0].StateTx {
			t.Fatalf("row %d of one transaction carries %v in transaction %d, want %v in %d, the first row's", row.StateSeq, row.StateAt, row.StateTx, group[0].StateAt, group[0].StateTx)
		}
	}
	if group[0].StateTx == rows[2].StateTx {
		t.Fatalf("two transactions' rows carry the same transaction %d", group[0].StateTx)
	}
	t.Logf("three rows of one transaction share %v and transaction %d", group[0].StateAt, group[0].StateTx)

	// A transaction whose commit needs the counter row while another transaction holds it waits
	// for that commit, and no longer. The holder takes the lock as its own commit would, by
	// running the deferred trigger now, and stays open.
	holder := begin()
	enqueue(holder, stateChangeRow(t, project, "LEGION-7", now))
	if _, err := holder.Exec(ctx, "set constraints outbox_state_sequence immediate"); err != nil {
		t.Fatalf("run the holder's commit trigger before its commit: %v", err)
	}
	if own := stateRowsOf(t, holder, project); own[len(own)-1].StateSeq != 7 {
		t.Fatalf("the holder's row = %+v, want sequence 7, taken with the counter row's lock", own[len(own)-1])
	}
	waiter := begin()
	enqueue(waiter, stateChangeRow(t, project, "LEGION-8", now))
	var pid int
	if err := waiter.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the waiting transaction's backend: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- waiter.Commit(ctx) }()
	testwait.Eventually(t, "the second commit to wait on the counter row's lock", func() bool {
		var waiting bool
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether the second commit waits on a lock: %v", err)
		}
		return waiting
	})
	select {
	case err := <-waited:
		t.Fatalf("the second commit returned %v while the holder still held the counter row", err)
	default:
	}
	commit(holder)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("the second commit after the holder's = %v, want it committed: it waited for a commit, which ends", err)
		}
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatalf("the second commit did not end once the holder committed")
	}
	rows = committed()
	pair := rows[len(rows)-2:]
	if got, seqs := stateLabels(t, pair), stateSeqs(pair); !slices.Equal(got, []string{"LEGION-7", "LEGION-8"}) || !slices.Equal(seqs, []int64{7, 8}) {
		t.Fatalf("the holder's and the waiter's rows = %v at %v, want LEGION-7 at 7 and LEGION-8 at 8", got, seqs)
	}
	t.Logf("the second commit waited on the counter row until the holder committed, then took sequence 8")

	// The clock went back an hour, which leaves the counter's time an hour ahead of it: a row's
	// time is the previous one's plus a microsecond rather than the clock's, and every row of one
	// transaction still shares it.
	var ahead time.Time
	if err := st.Pool().QueryRow(ctx, `update state_publication set last_at = clock_timestamp() + interval '1 hour'
		where project = $1 returning last_at`, project).Scan(&ahead); err != nil {
		t.Fatalf("set LEGION's counter an hour ahead of the clock: %v", err)
	}
	behind := begin()
	enqueue(behind, stateChangeRow(t, project, "LEGION-9", now))
	commit(behind)
	both := begin()
	enqueue(both, stateChangeRow(t, project, "LEGION-10", now))
	enqueue(both, stateChangeRow(t, project, "LEGION-11", now))
	commit(both)
	rows = committed()
	tail := rows[len(rows)-3:]
	for i, want := range []time.Time{ahead.Add(time.Microsecond), ahead.Add(2 * time.Microsecond), ahead.Add(2 * time.Microsecond)} {
		if !tail[i].StateAt.Equal(want) {
			t.Fatalf("row %d's time = %v behind a clock an hour slow, want %v", tail[i].StateSeq, tail[i].StateAt, want)
		}
	}
	for i := 1; i < len(rows); i++ {
		previous, row := rows[i-1], rows[i]
		if row.StateSeq != previous.StateSeq+1 {
			t.Fatalf("sequence %d follows %d, want no gap", row.StateSeq, previous.StateSeq)
		}
		if row.StateTx == previous.StateTx && !row.StateAt.Equal(previous.StateAt) {
			t.Fatalf("rows %d and %d of one transaction carry %v and %v, want one time", previous.StateSeq, row.StateSeq, previous.StateAt, row.StateAt)
		}
		if row.StateTx != previous.StateTx && !row.StateAt.After(previous.StateAt) {
			t.Fatalf("row %d of a later transaction carries %v, not after row %d's %v", row.StateSeq, row.StateAt, previous.StateSeq, previous.StateAt)
		}
	}
	if seq := stateSeq(project); seq != 11 {
		t.Fatalf("StateSeq = %d, want 11, the last committed row's", seq)
	}
	t.Logf("eleven rows took sequences 1 to 11 with no gap, and no transaction's time is before an earlier one's")

	// The lane: only the lowest unfinished state row of the project is claimable.
	inTx(t, st, func(tx pgx.Tx) {
		enqueue(tx, stateChangeRow(t, "INFRA", "INFRA-1", now))
		must(t, records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: project, Steps: []DesignStep{DesignStepSpec}}, now))
	})
	due := func(project string, at time.Time) (state []OutboxRow, other []OutboxKind) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := records.DueRows(ctx, tx, project, "", "", nil, at)
			must(t, err)
			for _, row := range rows {
				if LaneOf(row.Kind) == LaneState {
					state = append(state, row)
				} else {
					other = append(other, row.Kind)
				}
			}
		})
		return state, other
	}
	state, other := due(project, now)
	if seqs := stateSeqs(state); !slices.Equal(seqs, []int64{1}) || !slices.Equal(other, []OutboxKind{OutboxKindGatedStepsPublish}) {
		t.Fatalf("LEGION's due rows = state rows at %v and %v, want the state row at 1 alone and the gated-steps publish its project key also carries", seqs, other)
	}
	if infra, _ := due("INFRA", now); len(infra) != 1 || infra[0].StateSeq != 1 || stateSeq("INFRA") != 1 {
		t.Fatalf("INFRA's due state rows = %+v, want its own first row, at its own sequence 1: LEGION's lane holds no other project's", infra)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, ok, err := records.ClaimRow(ctx, tx, rows[1].ID, now, time.Minute)
		must(t, err)
		if ok {
			t.Fatalf("ClaimRow of the state row at 2 claimed it while the row at 1 is unfinished")
		}
	})
	var head OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		var ok bool
		var err error
		head, ok, err = records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
		must(t, err)
		if !ok || head.StateSeq != 1 {
			t.Fatalf("ClaimRow of the state row at 1 = %+v, %t, want it claimed", head, ok)
		}
	})
	// The head fails and waits for its retry: every later row of the lane waits behind it.
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, head.ID, head.LeaseToken, now.Add(time.Minute), "the listener refused the publish", nil))
	})
	if state, _ := due(project, now); len(state) != 0 {
		t.Fatalf("LEGION's due state rows while the row at 1 waits for its retry = %v, want none", stateSeqs(state))
	}
	retry := now.Add(2 * time.Minute)
	if state, _ := due(project, retry); !slices.Equal(stateSeqs(state), []int64{1}) {
		t.Fatalf("LEGION's due state rows at the retry = %v, want the row at 1 again, alone", stateSeqs(state))
	}
	inTx(t, st, func(tx pgx.Tx) {
		claimed, ok, err := records.ClaimRow(ctx, tx, head.ID, retry, time.Minute)
		must(t, err)
		if !ok {
			t.Fatalf("ClaimRow of the retried row at 1 claimed nothing")
		}
		must(t, records.FinishOutbox(ctx, tx, claimed.ID, claimed.LeaseToken))
	})
	if state, _ := due(project, retry); !slices.Equal(stateSeqs(state), []int64{2}) || stateLabels(t, state)[0] != "LEGION-1" {
		t.Fatalf("LEGION's due state rows once the row at 1 finished = %v, want the row at 2 alone", stateSeqs(state))
	}
	t.Logf("the lane offered the row at 1 alone, held the rest behind its retry, and offered the row at 2 once it finished")
}

// The state lane's list of one issue's due rows (stateHeadSQL) offers exactly the rows the outbox's
// general list of that issue offers (dueRowsOfIssueSQL, which holds every rule of
// outboxClaimable), and at most one, under the lane's own kinds, each state kind alone and two of
// the three, at every step a lane goes through: the lane empty; LEGION's head due and unleased,
// beside INFRA's own state rows, a gated-steps publish that carries LEGION's key and an open pause
// of LEGION, none of which holds a state row back; the head under a live lease, then with its
// lease lapsed; the head inside its retry's backoff and past it; a head of a kind not asked for, a
// state_admission asked for as a state_change and the reverse; another project's key; a runner
// whose lease on the head lapsed and was taken by another, whose finish (FinishStateRows) is
// ErrOutboxLeaseLost and finishes no row, the list offering nothing while the other runner holds
// the head and the next transaction's head once it finishes; and the lane drained.
func TestTheStateLanesListOffersWhatTheOutboxRulesOffer(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	const project = "LEGION"

	// agree holds the lists of issue's state rows under project to the general list at at, and the
	// lane's own list to the rows at the sequences want.
	agree := func(step, project, issue string, at time.Time, want ...int64) {
		t.Helper()
		if got := stateSeqs(requireTheStateListAgrees(t, st, step, project, issue, at)); !slices.Equal(got, want) {
			t.Fatalf("%s: the state lane's list of %s = rows at %v, want %v", step, issue, got, want)
		}
	}
	// commitState commits one transaction that queues a state row of project of each of kinds.
	commitState := func(project string, kinds ...OutboxKind) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			for _, kind := range kinds {
				must(t, records.Enqueue(ctx, tx, stateRowOf(t, project, kind, now)))
			}
		})
	}
	// claim leases project's state row at seq for a minute from at.
	claim := func(project string, seq int64, at time.Time) OutboxRow {
		t.Helper()
		var id int64
		for _, row := range stateRowsOf(t, st.Pool(), project) {
			if row.StateSeq == seq {
				id = row.ID
			}
		}
		if id == 0 {
			t.Fatalf("%s has no state row at %d", project, seq)
		}
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("ClaimRow of %s's state row at %d at %v claimed nothing", project, seq, at)
			}
		})
		return claimed
	}
	// finish finishes head and the rows of its transaction through sequence through, in a
	// transaction of its own that rolls back on an error, as the lane's runner does.
	finish := func(head OutboxRow, through int64) error {
		t.Helper()
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return records.FinishStateRows(ctx, tx, head, through)
		})
	}

	agree("the empty lane", project, project, now)

	commitState(project, OutboxKindStateChange)
	commitState(project, OutboxKindStateAdmission, OutboxKindStateChange)
	commitState(project, OutboxKindStateBoot)
	commitState("INFRA", OutboxKindStateChange, OutboxKindStateBoot)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: project, Steps: []DesignStep{DesignStepSpec}}, now))
	})
	_, asked, err := st.Pause(ctx, store.PauseRequest{Project: project, By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: now,
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("this project has no claim to stop")
		}})
	must(t, err)
	if len(asked) != 0 {
		t.Fatalf("the pause asked to stop %+v, want nothing: the project has no claim", asked)
	}
	if seqs := stateSeqs(stateRowsOf(t, st.Pool(), project)); !slices.Equal(seqs, []int64{1, 2, 3, 4}) {
		t.Fatalf("LEGION's committed state rows = %v, want sequences 1 to 4", seqs)
	}
	agree("the head due and unleased", project, project, now, 1)

	claim(project, 1, now)
	agree("the head under a live lease", project, project, now)
	lapsed := now.Add(2 * time.Minute)
	agree("the head with its lease lapsed", project, project, lapsed, 1)

	head := claim(project, 1, lapsed)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, head.ID, head.LeaseToken, now.Add(10*time.Minute), "the listener refused the publish", nil))
	})
	agree("the head inside its backoff", project, project, now.Add(5*time.Minute))
	retried := now.Add(11 * time.Minute)
	agree("the head past its backoff", project, project, retried, 1)

	head = claim(project, 1, retried)
	must(t, finish(head, head.StateSeq))
	agree("a state_admission at the head, a state_change behind it", project, project, retried, 2)

	agree("INFRA's key under LEGION", project, "INFRA", retried)
	agree("INFRA's own lane", "INFRA", "INFRA", retried, 1)

	// A runner whose lease lapsed before its finish, and another that took the head since.
	first := claim(project, 2, retried)
	var after []OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		after, err = records.StateRowsAfter(ctx, tx, first)
		must(t, err)
	})
	if seqs := stateSeqs(after); !slices.Equal(seqs, []int64{3}) {
		t.Fatalf("the rows that committed with the head at 2 = %v, want the row at 3", seqs)
	}
	taken := retried.Add(2 * time.Minute)
	second := claim(project, 2, taken)
	if err := finish(first, 3); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("the first runner's finish once the second took the head = %v, want %v", err, ErrOutboxLeaseLost)
	}
	if seqs := stateSeqs(stateRowsOf(t, st.Pool(), project)); !slices.Equal(seqs, []int64{2, 3, 4}) {
		t.Fatalf("LEGION's state rows after the first runner's lost finish = %v, want 2, 3 and 4: it finishes none", seqs)
	}
	agree("the head under the second runner's lease", project, project, taken)
	must(t, finish(second, 3))
	agree("the head after the second runner's finish", project, project, taken, 4)

	must(t, finish(claim(project, 4, taken), 4))
	must(t, finish(claim("INFRA", 1, taken), 2))
	agree("LEGION's lane drained", project, project, taken)
	agree("INFRA's lane drained", "INFRA", "INFRA", taken)
	for _, of := range []string{project, "INFRA"} {
		if left := stateRowsOf(t, st.Pool(), of); len(left) != 0 {
			t.Fatalf("%s's state rows once drained = %v, want none", of, stateSeqs(left))
		}
	}
}

// No committed state row lacks its sequence, its time or its transaction, whatever shape the
// transaction that queued it took. The state lane's list (stateHeadSQL) reads only state rows that
// carry a sequence, where the outbox's general rule (outboxInOrder) would also offer one with
// none, so the two agree only while every state row another transaction can see carries one. That
// holds because the deferred commit trigger of migration 20261126163320_state_events is the only
// writer of the three columns, it fires at the commit for every inserted state row that still
// exists then, and no statement changes an outbox row's kind. Each shape commits a row of each
// state kind: a plain commit; a transaction that runs `set constraints all immediate` after
// queuing, and then queues more; one that updates its own queued rows before its commit, as a
// retry would; rows queued inside a released savepoint; a transaction whose rolled-back savepoint
// held other state rows; and two transactions on connections of their own that commit one after
// the other while both hold queued rows. Once every shape has committed, the state lane's list
// agrees with the general list.
func TestEveryCommittedStateRowCarriesItsSequence(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	const project = "LEGION"

	// begin opens a transaction on a connection of its own, which the test commits.
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	exec := func(tx pgx.Tx, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// queue queues a row of each state kind in tx.
	queue := func(tx pgx.Tx) {
		t.Helper()
		for _, kind := range LaneKinds(LaneState) {
			must(t, records.Enqueue(ctx, tx, stateRowOf(t, project, kind, now)))
		}
	}
	commit := func(tx pgx.Tx) {
		t.Helper()
		must(t, tx.Commit(ctx))
	}
	// requireSequenced reads, through the pool, that the shape's commit added queued state rows and
	// that no committed state row lacks its sequence, its time or its transaction.
	committed := 0
	requireSequenced := func(shape string, queued int) {
		t.Helper()
		committed += queued
		var rows, bare int
		if err := st.Pool().QueryRow(ctx, `select count(*), count(*) filter (where state_seq is null or state_at is null or state_tx is null)
			from outbox where kind = any($1)`, stateKindNames).Scan(&rows, &bare); err != nil {
			t.Fatalf("%s: read the committed state rows: %v", shape, err)
		}
		if bare != 0 {
			t.Fatalf("%s: %d of the %d committed state rows lack a sequence, a time or a transaction", shape, bare, rows)
		}
		if rows != committed {
			t.Fatalf("%s: %d committed state rows, want %d", shape, rows, committed)
		}
	}

	plain := begin()
	queue(plain)
	commit(plain)
	requireSequenced("a plain commit", 3)

	immediate := begin()
	queue(immediate)
	exec(immediate, "set constraints all immediate")
	queue(immediate)
	commit(immediate)
	requireSequenced("a commit after set constraints all immediate", 6)

	updated := begin()
	queue(updated)
	tag, err := updated.Exec(ctx, "update outbox set next_at = $1 where issue = $2 and state_seq is null", now.Add(time.Minute), project)
	must(t, err)
	if tag.RowsAffected() != 3 {
		t.Fatalf("updated %d queued rows before their commit, want all three state kinds", tag.RowsAffected())
	}
	commit(updated)
	requireSequenced("a commit of rows its own transaction updated", 3)

	released := begin()
	exec(released, "savepoint queued")
	queue(released)
	exec(released, "release savepoint queued")
	commit(released)
	requireSequenced("a commit of rows a released savepoint queued", 3)

	rolledBack := begin()
	queue(rolledBack)
	exec(rolledBack, "savepoint dropped")
	queue(rolledBack)
	exec(rolledBack, "rollback to savepoint dropped")
	commit(rolledBack)
	requireSequenced("a commit whose rolled-back savepoint queued other rows", 3)

	first, second := begin(), begin()
	queue(first)
	queue(second)
	commit(first)
	requireSequenced("the first of two open transactions committed", 3)
	commit(second)
	requireSequenced("the second of two open transactions committed", 3)

	if seqs := stateSeqs(requireTheStateListAgrees(t, st, "after every shape", project, project, now)); !slices.Equal(seqs, []int64{1}) {
		t.Fatalf("the state lane's list after every shape = rows at %v, want the head at 1", seqs)
	}
}
