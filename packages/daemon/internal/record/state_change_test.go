// These tests live in the external test package so that they can read the state route's own
// projection (internal/projection), which imports this package: each state event is held to the
// view GET /legion/v1/state serves of the same store before and after the write.
package record_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	// changeProject is the Dispatch project of every issue these tests write, and so the issue
	// column of every state row they queue.
	changeProject = "LEGION"
	// changeRun is the run id the publishing store of these tests stamps on its rows.
	changeRun = "5e0c8a7d-2b4f-4d61-9c3e-8f1a6b2d7e94"
)

// routeFields is the five fields Dispatch observes of an issue, by field, each as the state route
// serves it at the issue: the JSON value, or null where the route serves none.
type routeFields map[record.StateField]string

// changeRig is one migrated store, and the record store that writes through it with the state
// events on (record.Postgres.PublishState).
type changeRig struct {
	st      *store.Store
	records *record.Postgres
}

func newChangeRig(t *testing.T) *changeRig {
	t.Helper()
	records := record.NewStore()
	records.PublishState(changeRun, nil)
	return &changeRig{st: testpg.CloneStore(t, "legion_record_test"), records: records}
}

// moved is what one transaction did: the route's view of its issue before and after it, and the
// state changes of that issue it queued, in the order it queued them.
type moved struct {
	before, after routeFields
	changes       []record.StateChange
}

// commit runs write in a transaction of its own and commits it, whatever write answers: a write
// the store refused (PutIssue's checks of the record it is handed) is committed too, so the test
// reads what such a write leaves in a transaction that goes on to commit.
func (r *changeRig) commit(t *testing.T, key string, write func(ctx context.Context, tx pgx.Tx)) moved {
	t.Helper()
	return r.run(t, key, write, true)
}

// rollBack runs write in a transaction of its own and rolls it back.
func (r *changeRig) rollBack(t *testing.T, key string, write func(ctx context.Context, tx pgx.Tx)) moved {
	t.Helper()
	return r.run(t, key, write, false)
}

func (r *changeRig) run(t *testing.T, key string, write func(ctx context.Context, tx pgx.Tx), commit bool) moved {
	t.Helper()
	return r.runOver(t, []string{key}, write, commit)[key]
}

// runOver runs write in a transaction of its own, which it commits or rolls back, and answers what
// that one transaction did to each issue of keys. The transaction is the daemon's own
// (store.TransactWith), so the settles its writes register run at its end (package precommit), the
// comparison of the trees among them (record.Postgres's watchTrees).
func (r *changeRig) runOver(t *testing.T, keys []string, write func(ctx context.Context, tx pgx.Tx), commit bool) map[string]moved {
	t.Helper()
	ctx := context.Background()
	before, queued := map[string]routeFields{}, map[string]int{}
	for _, key := range keys {
		before[key], queued[key] = r.view(t, key), len(r.changesOf(t, key))
	}
	errRolledBack := errors.New("the test rolls the transaction back")
	err := store.TransactWith(ctx, r.st.Pool(), pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		write(ctx, tx)
		if !commit {
			return errRolledBack
		}
		return nil
	})
	switch {
	case commit && err != nil:
		t.Fatalf("commit: %v", err)
	case !commit && !errors.Is(err, errRolledBack):
		t.Fatalf("roll back: %v", err)
	}
	got := make(map[string]moved, len(keys))
	for _, key := range keys {
		got[key] = moved{before: before[key], after: r.view(t, key), changes: r.changesOf(t, key)[queued[key]:]}
	}
	return got
}

// put is a write of issue through the publishing store, which a step expects to succeed.
func (r *changeRig) put(t *testing.T, issue record.Issue) func(context.Context, pgx.Tx) {
	return func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		if err := r.records.PutIssue(ctx, tx, issue); err != nil {
			t.Fatalf("put %s: %v", issue.Key, err)
		}
	}
}

// copyRow is a write of the copy's row of key under the parent of ("" for none) at seq through the
// publishing store (record.Store.PutDispatchIssue), which a step expects to succeed.
func (r *changeRig) copyRow(t *testing.T, key, of string, seq int64) func(context.Context, pgx.Tx) {
	return func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: changeProject, Seq: seq,
			Status: record.Carry("in_progress"), Parent: record.Carry(of), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("write the copy's row of %s under %q: %v", key, of, err)
		}
	}
}

// view is what the state route serves of key, field by field: the route's projection over the
// store (projection.Project, as the daemon's state source runs it, in a repeatable-read
// transaction), the issue's view encoded as the route encodes it, and each field read off that
// encoding — the slot as its index — null where the view carries none, and every field null for an
// issue the view does not hold.
func (r *changeRig) view(t *testing.T, key string) routeFields {
	t.Helper()
	ctx := context.Background()
	fields := routeFields{record.StateFieldPhase: "null", record.StateFieldTree: "null", record.StateFieldSlot: "null", record.StateFieldWaitingOn: "null",
		stepRoleField: "null"}
	var state api.State
	if err := pgx.BeginTxFunc(ctx, r.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		state, err = projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: changeProject, Now: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatalf("project the state: %v", err)
	}
	issue, served := state.Issues[key]
	if !served {
		return fields
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		t.Fatalf("encode the view of %s: %v", key, err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("decode the view of %s: %v", key, err)
	}
	for field, name := range map[record.StateField]string{record.StateFieldPhase: "phase", record.StateFieldTree: "tree", record.StateFieldWaitingOn: "waitingOn",
		stepRoleField: "stepRole"} {
		if value, ok := wire[name]; ok {
			fields[field] = canonical(t, value)
		}
	}
	if slot, ok := wire["slot"]; ok {
		var view struct {
			Index json.RawMessage `json:"index"`
		}
		if err := json.Unmarshal(slot, &view); err != nil {
			t.Fatalf("decode the slot of %s: %v", key, err)
		}
		fields[record.StateFieldSlot] = canonical(t, view.Index)
	}
	return fields
}

// changesOf is every state change of key the outbox holds, in the order it was queued, each read
// back through the outbox's own decoder from a row whose issue column is the bare project key.
func (r *changeRig) changesOf(t *testing.T, key string) []record.StateChange {
	t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select kind, issue, payload from outbox
		where kind = $1 and payload->>'issue' = $2 order by id`, string(record.OutboxKindStateChange), key)
	if err != nil {
		t.Fatalf("read the state changes of %s: %v", key, err)
	}
	defer rows.Close()
	var changes []record.StateChange
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read a state change of %s: %v", key, err)
		}
		if row.Issue != changeProject {
			t.Fatalf("a state change of %s is queued under %q, want the bare project key %s: the project's state lane", key, row.Issue, changeProject)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode a state change of %s: %v", key, err)
		}
		changes = append(changes, payload.(record.StateChange))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the state changes of %s: %v", key, err)
	}
	return changes
}

// canonical is raw as one canonical JSON text, so two encodings of one value — the route's, and
// the one Postgres stores a payload's jsonb in — compare equal.
func canonical(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", raw, err)
	}
	return string(out)
}

// assertMoved holds one transaction's state changes of key to the route's view of key. A
// transaction that moves no field of want queues none, and the route's view of every field is
// what it was. Otherwise the fields its changes of key name, in the order it queued them, are the
// fields of want in want's order, each from the value the route served before the transaction to
// the value it serves after it, and every change is of the project and from the run; every field
// want does not name the route still serves as it did. A write of the record names its own fields
// in one change (record.ObservationOf), and the tree it moved in one change more, which the
// transaction's end queues (record.Postgres's watchTrees), so a want that names the tree names it
// last. It answers the changes' values, field by field: where each named field went from, and to.
func assertMoved(t *testing.T, key string, got moved, want ...record.StateField) (from, to routeFields) {
	t.Helper()
	for _, field := range []record.StateField{record.StateFieldPhase, record.StateFieldTree, record.StateFieldSlot, record.StateFieldWaitingOn, stepRoleField} {
		if slices.Contains(want, field) == (got.before[field] == got.after[field]) {
			t.Fatalf("the route serves %s's %s as %s before and %s after the write, want it moved exactly when the test names it (%v): the test's premise",
				key, field, got.before[field], got.after[field], want)
		}
	}
	if len(want) == 0 {
		if len(got.changes) != 0 {
			t.Fatalf("a write that moved nothing Dispatch observes of %s queued %+v, want no state change", key, got.changes)
		}
		return nil, nil
	}
	if len(got.changes) == 0 || len(got.changes) > 2 {
		t.Fatalf("the write of %s queued %d state changes (%+v), want the ones naming %v", key, len(got.changes), got.changes, want)
	}
	var named []record.StateField
	from, to = routeFields{}, routeFields{}
	for _, change := range got.changes {
		if change.Project != changeProject || change.Run != changeRun || change.Issue != key {
			t.Fatalf("the state change of %s names project %q, run %q and issue %q, want %s, %s and %s", key, change.Project, change.Run, change.Issue, changeProject, changeRun, key)
		}
		for _, field := range change.Changes {
			named = append(named, field.Field)
			if field.Role != "" {
				t.Fatalf("the %s change of %s names the role %q, want none: only a claim change names one", field.Field, key, field.Role)
			}
			from[field.Field], to[field.Field] = canonical(t, field.Old), canonical(t, field.New)
		}
	}
	if !slices.Equal(named, want) {
		t.Fatalf("the state changes of %s name %v, want %v, in that order", key, named, want)
	}
	for _, field := range want {
		if from[field] != got.before[field] || to[field] != got.after[field] {
			t.Fatalf("the %s change of %s goes from %s to %s, want the route's own values, %s before the write and %s after it",
				field, key, from[field], to[field], got.before[field], got.after[field])
		}
	}
	return from, to
}

// slotMoved holds one transaction's state changes of key to one change naming the slot alone
// (assertMoved), from the index from to the index to, each as its JSON: null for no slot.
func slotMoved(t *testing.T, key string, got moved, from, to string) {
	t.Helper()
	gotOld, gotNew := assertMoved(t, key, got, record.StateFieldSlot)
	if gotOld[record.StateFieldSlot] != from || gotNew[record.StateFieldSlot] != to {
		t.Fatalf("the slot change of %s goes from %s to %s, want %s to %s", key, gotOld[record.StateFieldSlot], gotNew[record.StateFieldSlot], from, to)
	}
}

// changeIssue is a recorded root of the project in phase p.
func changeIssue(key string, p phase.Phase) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: changeProject, Title: key, Phase: p, Generation: 1, Status: "in_progress",
		Rank: "A", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

// A write of an issue queues, in its own transaction, one state change naming each field Dispatch
// observes of its record that the write moved (record.ObservationOf): its phase and what it waits
// on from a person, in that order, each from the value the state route served before the write to
// the value it serves after it, as the route encodes them — a time at the microsecond Postgres
// stores it at, not the nanosecond the write was handed. A write that moves its tree, the one the
// Dispatch chain gives it (record.ObservedTrees), queues one state change more naming that, at the
// transaction's end, and so does a write of a row of the copy that moves it: the first sighting of
// a parent the copy lacked moves the tree of each recorded issue under it, while the first sighting
// of a leaf the daemon does not record, a row no recorded issue's chain passes through, moves no
// tree and queues nothing. A first write names each field it gives a value from null, and no field
// it leaves null, the tree among them: every recorded issue is served a tree, its own key where its
// chain names no gate root above it. A write that moves none of them queues nothing, whatever
// else it writes — a status, a rank, the detail of an answer, the sequence a wait began at — and so
// does a write the store refused, a write that rolled back, and every write of a store whose state
// events are off.
func TestAnIssueWriteQueuesOneStateEventNamingEachFieldItMoved(t *testing.T) {
	r := newChangeRig(t)
	since := time.Date(2026, 11, 18, 9, 30, 0, 0, time.UTC)

	t.Run("a first insert names old null for each field it gives a value", func(t *testing.T) {
		root := changeIssue("LEGION-1", phase.Admitted)
		from, _ := assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)), record.StateFieldPhase, record.StateFieldTree)
		if from[record.StateFieldPhase] != "null" || from[record.StateFieldTree] != "null" {
			t.Fatalf("the first write of %s names its old values %v, want null for each", root.Key, from)
		}
		// An issue whose record stores no tree is served the tree its chain gives all the same.
		treeless := changeIssue("LEGION-2", phase.Planning)
		treeless.Tree = ""
		assertMoved(t, treeless.Key, r.commit(t, treeless.Key, r.put(t, treeless)), record.StateFieldPhase, record.StateFieldTree)
		// A root recorded in awaiting_person names what it waits on from null as well.
		waiting := changeIssue("LEGION-3", phase.AwaitingPerson)
		waiting.Awaiting = &record.Awaiting{Ask: "ask-3", Since: record.EventMark{Seq: 4, At: since}}
		from, _ = assertMoved(t, waiting.Key, r.commit(t, waiting.Key, r.put(t, waiting)), record.StateFieldPhase, record.StateFieldWaitingOn, record.StateFieldTree)
		if from[record.StateFieldWaitingOn] != "null" {
			t.Fatalf("the first write of %s names its old waitingOn %s, want null", waiting.Key, from[record.StateFieldWaitingOn])
		}
	})

	t.Run("phase", func(t *testing.T) {
		issue := changeIssue("LEGION-10", phase.Admitted)
		r.commit(t, issue.Key, r.put(t, issue))
		issue.Phase = phase.Planning
		_, to := assertMoved(t, issue.Key, r.commit(t, issue.Key, r.put(t, issue)), record.StateFieldPhase)
		if to[record.StateFieldPhase] != `"planning"` {
			t.Fatalf("the phase change of %s goes to %s, want \"planning\"", issue.Key, to[record.StateFieldPhase])
		}
	})

	// The tree an issue is served is its gate root on its Dispatch chain (R22 of
	// dispatch://INFRA-3320), so a move of its parent in the copy of Dispatch's issues moves it,
	// and so does a write of another record on that chain: a parent that leaves Legion's work
	// leaves its child a root of its own. Each such transaction queues one change naming the tree
	// of each issue it moved, and none for an issue whose tree it left as it was.
	t.Run("tree moved by the Dispatch chain", func(t *testing.T) {
		parent, child := changeIssue("LEGION-19", phase.Implementing), changeIssue("LEGION-20", phase.Implementing)
		child.Tree = parent.Key
		r.commit(t, parent.Key, r.copyRow(t, parent.Key, "", 1))
		r.commit(t, child.Key, r.copyRow(t, child.Key, "", 1))
		r.commit(t, parent.Key, r.put(t, parent))
		r.commit(t, child.Key, r.put(t, child))
		_, to := assertMoved(t, child.Key, r.commit(t, child.Key, r.copyRow(t, child.Key, parent.Key, 2)), record.StateFieldTree)
		if to[record.StateFieldTree] != `"LEGION-19"` {
			t.Fatalf("the tree of %s once Dispatch moves it under %s goes to %s, want \"LEGION-19\"", child.Key, parent.Key, to[record.StateFieldTree])
		}
		parent.Status = "backlog"
		moved := r.runOver(t, []string{parent.Key, child.Key}, r.put(t, parent), true)
		assertMoved(t, parent.Key, moved[parent.Key])
		if _, to = assertMoved(t, child.Key, moved[child.Key], record.StateFieldTree); to[record.StateFieldTree] != `"LEGION-20"` {
			t.Fatalf("the tree of %s once %s leaves Legion's work goes to %s, want its own key", child.Key, parent.Key, to[record.StateFieldTree])
		}
		assertMoved(t, child.Key, r.rollBack(t, child.Key, r.copyRow(t, child.Key, "", 3)))
	})

	// The trees are those of recorded issues, and a recorded issue's chain reaches another issue
	// only through a row of the copy that names it as its parent. So the first sighting of a leaf
	// the daemon does not record moves no tree, and the first sighting of a parent the copy lacked,
	// which the daemon does not record either, moves the tree of the recorded issue under it: that
	// issue's chain stopped at the missing row, so it was its own tree, and it is the gate root's
	// above the parent once the row is there.
	t.Run("the first sighting of a row of the copy", func(t *testing.T) {
		root, member := changeIssue("LEGION-91", phase.Implementing), changeIssue("LEGION-92", phase.Implementing)
		const parent, leaf = "LEGION-93", "LEGION-94"
		r.commit(t, root.Key, r.copyRow(t, root.Key, "", 1))
		r.commit(t, member.Key, r.copyRow(t, member.Key, parent, 1))
		r.commit(t, root.Key, r.put(t, root))
		r.commit(t, member.Key, r.put(t, member))
		moved := r.runOver(t, []string{leaf, root.Key, member.Key}, r.copyRow(t, leaf, root.Key, 1), true)
		assertMoved(t, leaf, moved[leaf])
		assertMoved(t, root.Key, moved[root.Key])
		assertMoved(t, member.Key, moved[member.Key])
		moved = r.runOver(t, []string{parent, root.Key, member.Key}, r.copyRow(t, parent, root.Key, 1), true)
		assertMoved(t, parent, moved[parent])
		assertMoved(t, root.Key, moved[root.Key])
		from, to := assertMoved(t, member.Key, moved[member.Key], record.StateFieldTree)
		if from[record.StateFieldTree] != `"LEGION-92"` || to[record.StateFieldTree] != `"LEGION-91"` {
			t.Fatalf("the tree of %s once the copy holds its parent %s under %s goes from %s to %s, want from its own key to \"LEGION-91\"",
				member.Key, parent, root.Key, from[record.StateFieldTree], to[record.StateFieldTree])
		}
	})

	t.Run("entering and leaving awaiting_person", func(t *testing.T) {
		root := changeIssue("LEGION-30", phase.Planning)
		r.commit(t, root.Key, r.put(t, root))
		root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{GateVersion: 2, Artifact: "artifact-30", Since: record.EventMark{Seq: 9, At: since}}
		_, to := assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)), record.StateFieldPhase, record.StateFieldWaitingOn)
		if want := fmt.Sprintf(`{"artifactId":"artifact-30","gateVersion":2,"kind":"gate","since":"%s"}`, since.Format(time.RFC3339Nano)); to[record.StateFieldWaitingOn] != want {
			t.Fatalf("the wait %s entered is %s, want %s", root.Key, to[record.StateFieldWaitingOn], want)
		}
		root.Phase, root.Awaiting = phase.Planning, nil
		_, to = assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)), record.StateFieldPhase, record.StateFieldWaitingOn)
		if to[record.StateFieldWaitingOn] != "null" {
			t.Fatalf("the wait %s left goes to %s, want null", root.Key, to[record.StateFieldWaitingOn])
		}
	})

	t.Run("an answer that moves answeredAt", func(t *testing.T) {
		root := changeIssue("LEGION-40", phase.AwaitingPerson)
		root.Awaiting = &record.Awaiting{Ask: "ask-40", Since: record.EventMark{Seq: 3, At: since}}
		r.commit(t, root.Key, r.put(t, root))
		// The answer is handed in at a nanosecond, which Postgres stores at the microsecond: the
		// event carries the stored time, the one the route serves, not the value handed in.
		answered := time.Date(2026, 11, 18, 10, 0, 0, 123456789, time.UTC)
		root.Awaiting.AnsweredAt, root.Awaiting.AnsweredBy, root.Awaiting.AnsweredDetail = &answered, record.AnsweredByAsk, "ask-40"
		_, to := assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)), record.StateFieldWaitingOn)
		var view record.WaitingOnView
		if err := json.Unmarshal([]byte(to[record.StateFieldWaitingOn]), &view); err != nil {
			t.Fatalf("decode the answered wait of %s: %v", root.Key, err)
		}
		if at := view.AnsweredAt; at == nil || at.Nanosecond()%int(time.Microsecond) != 0 || at.Sub(answered).Abs() >= time.Microsecond ||
			view.AnsweredBy != record.AnsweredByAsk {
			t.Fatalf("the answered wait of %s = %+v, want it answered by %s within a microsecond of %s and at a whole microsecond, the time Postgres stores",
				root.Key, view, record.AnsweredByAsk, answered.Format(time.RFC3339Nano))
		}
	})

	t.Run("a write that moves nothing observed writes none", func(t *testing.T) {
		root := changeIssue("LEGION-50", phase.AwaitingPerson)
		answered := time.Date(2026, 11, 18, 11, 0, 0, 500100, time.UTC)
		root.Awaiting = &record.Awaiting{Ask: "ask-50", AnsweredAt: &answered, AnsweredBy: record.AnsweredByReply,
			AnsweredDetail: "ask-51", Since: record.EventMark{Seq: 6, At: since}}
		r.commit(t, root.Key, r.put(t, root))
		// The same record written again.
		assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)))
		// Columns Dispatch observes nothing of.
		root.Status, root.Rank, root.Title, root.LastDispatchSeq = "todo", "B", "retitled", 2
		assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)))
		// awaiting_answered_detail alone, which the waitingOn view does not carry.
		root.Awaiting.AnsweredDetail = "ask-52"
		assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)))
		// awaiting_since_seq alone, which the view does not carry either: it carries the time.
		root.Awaiting.Since.Seq = 7
		assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)))
		// An answer handed in at another nanosecond of the microsecond Postgres stores.
		again := answered.Add(100)
		root.Awaiting.AnsweredAt = &again
		assertMoved(t, root.Key, r.commit(t, root.Key, r.put(t, root)))
	})

	t.Run("a refused write writes none", func(t *testing.T) {
		issue := changeIssue("LEGION-60", phase.Admitted)
		r.commit(t, issue.Key, r.put(t, issue))
		refused := issue
		refused.Phase, refused.GitHubRepo = phase.Planning, "acme/gadgets"
		assertMoved(t, issue.Key, r.commit(t, issue.Key, func(ctx context.Context, tx pgx.Tx) {
			err := r.records.PutIssue(ctx, tx, refused)
			if err == nil || !strings.Contains(err.Error(), "GitHub's spelling acme/gadgets names another repository than acme/widgets") {
				t.Fatalf("the write of %s naming GitHub's spelling of another repository = %v, want it refused by PutIssue's checks: the test's premise", issue.Key, err)
			}
		}))
	})

	t.Run("a rolled-back write writes none", func(t *testing.T) {
		issue := changeIssue("LEGION-70", phase.Admitted)
		r.commit(t, issue.Key, r.put(t, issue))
		issue.Phase = phase.Planning
		assertMoved(t, issue.Key, r.rollBack(t, issue.Key, r.put(t, issue)))
		// A first insert rolled back leaves nothing either.
		fresh := changeIssue("LEGION-71", phase.Admitted)
		assertMoved(t, fresh.Key, r.rollBack(t, fresh.Key, r.put(t, fresh)))
	})

	t.Run("a store with the state events off writes none", func(t *testing.T) {
		off := record.NewStore()
		issue := changeIssue("LEGION-80", phase.Admitted)
		put := func(issue record.Issue) func(context.Context, pgx.Tx) {
			return func(ctx context.Context, tx pgx.Tx) {
				t.Helper()
				if err := off.PutIssue(ctx, tx, issue); err != nil {
					t.Fatalf("put %s: %v", issue.Key, err)
				}
			}
		}
		if got := r.commit(t, issue.Key, put(issue)); len(got.changes) != 0 || got.after[record.StateFieldPhase] != `"admitted"` {
			t.Fatalf("a first write through a store with its state events off queued %+v and the route serves %v, want none queued and the issue recorded", got.changes, got.after)
		}
		issue.Phase = phase.Planning
		if got := r.commit(t, issue.Key, put(issue)); len(got.changes) != 0 || got.after[record.StateFieldPhase] != `"planning"` {
			t.Fatalf("a phase change through a store with its state events off queued %+v and the route serves %v, want none queued and the phase moved", got.changes, got.after)
		}
	})
}

// stepRoleField is the field a state change names for the role of the step an issue at step runs,
// the route's `stepRole`.
const stepRoleField = record.StateFieldStepRole

// A move of a task from one step of a role the deployment defines to another, with the issue at
// step before and after, moves no phase: the role of the running step is what Dispatch reads of
// it, through the route's `stepRole` (metric 2 puts a step's hours on that role). So the write
// queues one state change naming the step role alone, from the role the route served before the
// move to the one it serves after it. The move out of the step names the phase and the step role,
// which goes to null. A write that moves neither queues nothing. The task moves first and the issue
// after it, in one transaction, as the workflow writes them (its moveTask, then WriteIssue), so the
// change is read against what the route served before the transaction, not against the plan rows
// the move already wrote.
func TestAMoveFromOneDeploymentStepToAnotherQueuesTheStepRoleItMoved(t *testing.T) {
	r := newChangeRig(t)
	issue := changeIssue("LEGION-50", phase.Step)
	at := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	r.commit(t, issue.Key, func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		r.put(t, issue)(ctx, tx)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "artifact-plan-50",
			Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-50-architect", GivenAt: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)}
		tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
			State: record.TaskRunning, Place: at(2)}}
		var steps []record.PlanStep
		for position, role := range []string{"implementer", "checker", "linter"} {
			steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: position + 1, Role: role, Type: "testing"})
		}
		steps[0].Type = "implementation"
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("put the plan of %s: %v", issue.Key, err)
		}
		// The plan was written after the issue, so the issue is written again: the workflow writes
		// the issue last in every transaction that moves its task.
		r.put(t, issue)(ctx, tx)
	})
	moveTo := func(p phase.Phase, place record.TaskPlace) func(context.Context, pgx.Tx) {
		return func(ctx context.Context, tx pgx.Tx) {
			t.Helper()
			if err := r.records.MoveTask(ctx, tx, issue.Key, issue.Generation, "a", place, record.TaskRunning); err != nil {
				t.Fatalf("move the task of %s to %+v: %v", issue.Key, place, err)
			}
			issue.Phase = p
			r.put(t, issue)(ctx, tx)
		}
	}

	from, to := assertMoved(t, issue.Key, r.commit(t, issue.Key, moveTo(phase.Step, at(3))), stepRoleField)
	if from[stepRoleField] != `"checker"` || to[stepRoleField] != `"linter"` {
		t.Fatalf("the move of %s from the checker's step to the linter's names its step role from %s to %s, want \"checker\" to \"linter\"",
			issue.Key, from[stepRoleField], to[stepRoleField])
	}
	// The control: the same write again moves nothing Dispatch observes.
	assertMoved(t, issue.Key, r.commit(t, issue.Key, r.put(t, issue)))
	from, to = assertMoved(t, issue.Key, r.commit(t, issue.Key, moveTo(phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})),
		record.StateFieldPhase, stepRoleField)
	if from[stepRoleField] != `"linter"` || to[stepRoleField] != "null" {
		t.Fatalf("the move of %s out of the linter's step names its step role from %s to %s, want \"linter\" to null",
			issue.Key, from[stepRoleField], to[stepRoleField])
	}
}

// The route and the state events name one step role for an issue whose task its owner stopped at
// a step, though a stopped task has no running step (record.Issue.Running): the route serves the
// role the issue's last write recorded (record.Issue.ObservedStepRole), which is the value the
// event compares (issues.observed_step_role). The checker's step 2 of `implementer checker linter`
// runs, and the route names the checker; the stop holds the issue, task-stopped, from step, and
// the one transaction that writes it queues a change of the phase alone, while the route still
// names the checker after it.
func TestTheRouteAndTheEventNameOneStepRoleForATaskStoppedAtAStep(t *testing.T) {
	r := newChangeRig(t)
	issue := changeIssue("LEGION-51", phase.Step)
	checkerStep := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	r.commit(t, issue.Key, func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		r.put(t, issue)(ctx, tx)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "artifact-plan-51",
			Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-51-architect", GivenAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}
		tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
			State: record.TaskRunning, Place: checkerStep}}
		var steps []record.PlanStep
		for position, role := range []string{"implementer", "checker", "linter"} {
			steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: position + 1, Role: role, Type: "testing"})
		}
		steps[0].Type = "implementation"
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("put the plan of %s: %v", issue.Key, err)
		}
		r.put(t, issue)(ctx, tx)
	})
	if served := r.view(t, issue.Key)[stepRoleField]; served != `"checker"` {
		t.Fatalf("premise: the route serves %s's step role as %s with its task running at the checker's step, want \"checker\"", issue.Key, served)
	}

	stop := func(ctx context.Context, tx pgx.Tx) {
		t.Helper()
		if err := r.records.StopTask(ctx, tx, issue.Key, issue.Generation, "a", "the owner stopped it"); err != nil {
			t.Fatalf("stop the task of %s: %v", issue.Key, err)
		}
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped}
		r.put(t, issue)(ctx, tx)
	}
	assertMoved(t, issue.Key, r.commit(t, issue.Key, stop), record.StateFieldPhase)
	if served := r.view(t, issue.Key)[stepRoleField]; served != `"checker"` {
		t.Fatalf("after the stop the route serves %s's step role as %s, want \"checker\", the role the state events name", issue.Key, served)
	}
}

// A write of a slot queues, in its own transaction, one state change naming the slot when it moved
// the index the state route serves at the slot's issue: from null to the index for a grant, from
// one index to the other for a move, and from the index to null for a release, whether ordinary
// (ReleaseSlot) or for what the issue waits on (ReleaseSlotForWait). The same index granted again
// queues nothing, and so do a release of an issue that holds no slot and a write that rolled
// back. The issues are recorded through a store with its state events off, so every state change
// these steps read is a slot's.
func TestASlotWriteQueuesOneStateEventNamingTheSlotItMoved(t *testing.T) {
	r := newChangeRig(t)
	admitted := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	recordIssue := func(t *testing.T, key string) {
		t.Helper()
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutIssue(ctx, tx, changeIssue(key, phase.Implementing))
		}); err != nil {
			t.Fatalf("record %s: %v", key, err)
		}
	}
	grantAt := func(t *testing.T, key string, index int, at time.Time) func(context.Context, pgx.Tx) {
		return func(ctx context.Context, tx pgx.Tx) {
			t.Helper()
			if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: at}); err != nil {
				t.Fatalf("grant %s slot %d: %v", key, index, err)
			}
		}
	}
	grant := func(t *testing.T, key string, index int) func(context.Context, pgx.Tx) {
		return grantAt(t, key, index, admitted)
	}
	release := func(t *testing.T, key string) func(context.Context, pgx.Tx) {
		return func(ctx context.Context, tx pgx.Tx) {
			t.Helper()
			if err := r.records.ReleaseSlot(ctx, tx, key); err != nil {
				t.Fatalf("release the slot of %s: %v", key, err)
			}
		}
	}
	releaseForWait := func(t *testing.T, key string) func(context.Context, pgx.Tx) {
		return func(ctx context.Context, tx pgx.Tx) {
			t.Helper()
			if err := r.records.ReleaseSlotForWait(ctx, tx, key, admitted.Add(time.Hour)); err != nil {
				t.Fatalf("release the slot of %s for its wait: %v", key, err)
			}
		}
	}

	t.Run("grant", func(t *testing.T) {
		const key = "LEGION-101"
		recordIssue(t, key)
		slotMoved(t, key, r.commit(t, key, grant(t, key, 10)), "null", "10")
	})

	t.Run("move", func(t *testing.T) {
		const key = "LEGION-102"
		recordIssue(t, key)
		r.commit(t, key, grant(t, key, 20))
		slotMoved(t, key, r.commit(t, key, grant(t, key, 21)), "20", "21")
	})

	t.Run("unchanged", func(t *testing.T) {
		const key = "LEGION-103"
		recordIssue(t, key)
		r.commit(t, key, grant(t, key, 30))
		// The same index granted again, at another moment: the index is all Dispatch observes.
		assertMoved(t, key, r.commit(t, key, grantAt(t, key, 30, admitted.Add(time.Minute))))
	})

	t.Run("release", func(t *testing.T) {
		const key = "LEGION-104"
		recordIssue(t, key)
		r.commit(t, key, grant(t, key, 40))
		slotMoved(t, key, r.commit(t, key, release(t, key)), "40", "null")
	})

	t.Run("release for a wait", func(t *testing.T) {
		const key = "LEGION-105"
		recordIssue(t, key)
		r.commit(t, key, grant(t, key, 50))
		slotMoved(t, key, r.commit(t, key, releaseForWait(t, key)), "50", "null")
		// The mark is written with the release, in the same statement.
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			issue, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if issue.ReleasedForWaitAt == nil || !issue.ReleasedForWaitAt.Equal(admitted.Add(time.Hour)) {
				t.Fatalf("the release of %s for its wait marks it at %v, want %s", key, issue.ReleasedForWaitAt, admitted.Add(time.Hour))
			}
			return nil
		}); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
	})

	t.Run("release of no slot", func(t *testing.T) {
		const key = "LEGION-106"
		recordIssue(t, key)
		assertMoved(t, key, r.commit(t, key, release(t, key)))
		assertMoved(t, key, r.commit(t, key, releaseForWait(t, key)))
	})

	t.Run("rollback", func(t *testing.T) {
		const key = "LEGION-107"
		recordIssue(t, key)
		assertMoved(t, key, r.rollBack(t, key, grant(t, key, 70)))
		r.commit(t, key, grant(t, key, 70))
		assertMoved(t, key, r.rollBack(t, key, grant(t, key, 71)))
		assertMoved(t, key, r.rollBack(t, key, release(t, key)))
		assertMoved(t, key, r.rollBack(t, key, releaseForWait(t, key)))
	})
}

// The slot releases of one transaction (ReleaseSlot) queue one state change for each slot they
// free, each naming the slot of its issue from the index the state route served before the
// transaction to null, in the order the releases ran, and none for an issue whose slot no release
// freed. A rolled-back pair queues nothing. The issues are recorded and granted their slots through
// a store with its state events off, so every state change these steps read is a release's.
func TestTheSlotReleasesOfOneTransactionQueueOneStateEventEach(t *testing.T) {
	r := newChangeRig(t)
	admitted := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	// seed records each of keys and grants each issue of slots its index.
	seed := func(t *testing.T, keys []string, slots map[string]int) {
		t.Helper()
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			for _, key := range keys {
				if err := records.PutIssue(ctx, tx, changeIssue(key, phase.Implementing)); err != nil {
					return err
				}
			}
			for key, index := range slots {
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: admitted}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("record %v: %v", keys, err)
		}
	}
	release := func(t *testing.T, keys ...string) func(context.Context, pgx.Tx) {
		return func(ctx context.Context, tx pgx.Tx) {
			t.Helper()
			for _, key := range keys {
				if err := r.records.ReleaseSlot(ctx, tx, key); err != nil {
					t.Fatalf("release the slot of %s: %v", key, err)
				}
			}
		}
	}
	// queued is the issue of every state change the outbox holds, in the order it was queued.
	queued := func(t *testing.T) []string {
		t.Helper()
		rows, err := r.st.Pool().Query(context.Background(), `select payload->>'issue' from outbox where kind = $1 order by id`,
			string(record.OutboxKindStateChange))
		if err != nil {
			t.Fatalf("read the state changes: %v", err)
		}
		issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the state changes: %v", err)
		}
		return issues
	}

	t.Run("two slots released in one transaction", func(t *testing.T) {
		const first, second, idle = "LEGION-202", "LEGION-201", "LEGION-203"
		seed(t, []string{first, second, idle}, map[string]int{second: 2, first: 1})
		before := len(queued(t))
		got := r.runOver(t, []string{first, second, idle}, release(t, first, second), true)
		for key, index := range map[string]string{first: "1", second: "2"} {
			slotMoved(t, key, got[key], index, "null")
		}
		assertMoved(t, idle, got[idle])
		if order := queued(t)[before:]; !slices.Equal(order, []string{first, second}) {
			t.Fatalf("the releases queued the state changes of %v, want %s's and then %s's, in the order they ran", order, first, second)
		}
	})

	t.Run("a rolled-back pair", func(t *testing.T) {
		const first, second = "LEGION-221", "LEGION-222"
		seed(t, []string{first, second}, map[string]int{first: 3, second: 4})
		got := r.runOver(t, []string{first, second}, release(t, first, second), false)
		assertMoved(t, first, got[first])
		assertMoved(t, second, got[second])
	})
}
