package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type safetyEffects struct {
	ends, released, suspensions int
	flowEnded, woken            bool
}

func (r *parentRootOrderRig) safetyEffectsOf(key string, flow int64) safetyEffects {
	r.t.Helper()
	var effects safetyEffects
	if err := r.w.pool.QueryRow(r.t.Context(), `select
		count(*) filter (where kind = 'supervise' and payload->>'op' = 'end_session'),
		count(*) filter (where kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'role' = $3 and payload->>'release' = 'true'),
		count(*) filter (where kind = 'issue_suspend'),
		coalesce((select ended_at is not null from flow_runs where id = $2), false)
		from outbox where issue = $1`, key, flow, string(claim.RoleImplementer)).Scan(
		&effects.ends, &effects.released, &effects.suspensions, &effects.flowEnded); err != nil {
		r.t.Fatal(err)
	}
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	_, effects.woken = r.queue.issues[key]
	return effects
}

func (r *parentRootOrderRig) seedStopReceipt(key string, seq int64, at time.Time) {
	r.t.Helper()
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, $3, $4)`,
		key, writeChild, seq, at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *parentRootOrderRig) seedMemberRun(issue record.Issue) int64 {
	r.t.Helper()
	worker, err := claim.NewToken("capture", issue.Key, claim.RoleImplementer)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'capture', $2, $3, $4, $5, $6, '/sessions/receipt.jsonl', 'idle', 0, 0, 0, 0)`,
		string(worker), issue.Tree, issue.Key, string(claim.RoleImplementer), int64(issue.Generation), "ses-"+issue.Key); err != nil {
		r.t.Fatal(err)
	}
	var flow int64
	if err := r.w.pool.QueryRow(r.t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ('CAPTURE', $1, now(), 'admission') returning id`, issue.Key).Scan(&flow); err != nil {
		r.t.Fatal(err)
	}
	return flow
}

func (r *parentRootOrderRig) seedActiveSource(at phase.Phase) record.Issue {
	r.t.Helper()
	source := record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
		Parent: new(writeRoot), Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B",
		LastDispatchSeq: 2, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	putOutboxIssue(r.t, r.w.pool, r.w.records, source)
	if _, err := r.w.pool.Exec(r.t.Context(), `update issues set stopped_by = '', stop_actor = '', stop_seq = 0 where key = $1`, writeChild); err != nil {
		r.t.Fatal(err)
	}
	return source
}

type receiptMember struct {
	key, tree, parent string
	generation        uint64
	closed, receipt   bool
}

func (r *parentRootOrderRig) seedReceiptMember(member receiptMember, receiptAt time.Time) int64 {
	r.t.Helper()
	issue := record.Issue{Key: member.key, Tree: member.tree, Parent: record.ParentOf(member.parent), Project: "CAPTURE", Title: member.key,
		Phase: phase.Implementing, Generation: member.generation, Status: "in_progress", DispatchStatus: "in_progress",
		LastDispatchSeq: 4, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if member.closed {
		issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, record.DoneStatus, record.DoneStatus
	}
	putOutboxIssue(r.t, r.w.pool, r.w.records, issue)
	if member.key == member.tree && !member.closed {
		openTree(r.t, r.w.pool, "CAPTURE", member.tree)
	}
	if member.receipt {
		r.seedStopReceipt(member.key, 3, receiptAt)
	}
	if member.closed {
		return 0
	}
	return r.seedMemberRun(issue)
}

func (r *parentRootOrderRig) requireReceiptKept(member receiptMember, flow int64, receiptAt time.Time) {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, member.key)
	wantPhase, wantStatus := phase.Implementing, "in_progress"
	if member.closed {
		wantPhase, wantStatus = phase.Done, record.DoneStatus
	}
	var actor string
	var seq int64
	var seen time.Time
	if err := r.w.pool.QueryRow(r.t.Context(), `select i.stop_actor, s.by_seq, s.seen_at from issues i
		join issue_stops_seen s on s.issue = i.key and s.by_key = $2 where i.key = $1`, member.key, writeChild).Scan(&actor, &seq, &seen); err != nil {
		r.t.Fatal(err)
	}
	effects := r.safetyEffectsOf(member.key, flow)
	if got.StoppedBy != "" || got.StopSeq != 0 || actor != "" || got.Generation != member.generation || got.ReadmittedGeneration != 0 ||
		got.ReadmittedSeq != 0 || got.Phase != wantPhase || got.Status != wantStatus || got.DispatchStatus != wantStatus ||
		got.Tree != member.tree || got.Parent == nil || *got.Parent != member.parent || got.LastDispatchSeq != 4 ||
		seq != 3 || !seen.Equal(receiptAt) || effects.ends != 0 || effects.suspensions != 0 {
		r.t.Fatalf("receipt-bearing member %s changed: %+v actor=%q receipt=%d at %s effects=%+v",
			member.key, got, actor, seq, seen, effects)
	}
	if member.closed {
		return
	}
	if effects.flowEnded {
		r.t.Fatalf("receipt-only resumed member %s lost its open flow run", member.key)
	}
	var session, state string
	if err := r.w.pool.QueryRow(r.t.Context(), `select session, state from claims where issue = $1 and role = $2`,
		member.key, string(claim.RoleImplementer)).Scan(&session, &state); err != nil {
		r.t.Fatal(err)
	}
	if session != "ses-"+member.key || state != "idle" {
		r.t.Fatalf("receipt-only resumed member %s changed its claim: session=%q state=%q", member.key, session, state)
	}
}

func (r *parentRootOrderRig) requirePendingTodo(asker record.OwnWriteAsker) {
	r.t.Helper()
	var pending int
	var reading, landed int64
	var requester, person, operation string
	if err := r.w.pool.QueryRow(r.t.Context(), `select count(*), min(reading_seq), min(landed_seq), min(requester), min(person), min(operation)
		from own_write_askers where issue = $1`, asker.Issue).Scan(&pending, &reading, &landed, &requester, &person, &operation); err != nil {
		r.t.Fatal(err)
	}
	if pending != 1 || reading != asker.ReadingSeq || landed != 0 || requester != string(asker.Requester) || person != asker.Person || operation != asker.Operation {
		r.t.Fatalf("partial history settled interrupted attribution: pending=%d reading=%d landed=%d requester=%q person=%q operation=%q",
			pending, reading, landed, requester, person, operation)
	}
}

func TestAnIndependentRootsSafetyHoldHonorsExistingDescendantReceipts(t *testing.T) {
	t.Parallel()
	const resumed, untouched = "CAPTURE-874", "CAPTURE-875"
	const resumedRoot, closedRoot = "CAPTURE-876", "CAPTURE-877"
	const resumedBelow, untouchedBelow = "CAPTURE-878", "CAPTURE-879"
	const unrecorded, untouchedUnderRoot = "CAPTURE-882", "CAPTURE-881"
	for _, tc := range []struct {
		name       string
		actor      dispatch.Actor
		verifying  bool
		controller bool
		unlabel    bool
	}{
		{name: "a person's park", actor: nativePerson},
		{name: "a session's park", actor: nativeManager},
		{name: "a controller's verification park", actor: nativeController, verifying: true, controller: true},
		{name: "a person's label removal", actor: nativePerson, unlabel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			status, changed := "backlog", "status"
			fields := map[string]any{"parent": writeRoot}
			if tc.unlabel {
				status, changed = "in_progress", "labels"
				fields["labels"] = []string{}
				fields["legion_label_change"] = "removed"
			}
			if tc.controller {
				fields["status_role"] = "controller"
			}
			fields["changed"] = []string{changed}
			park := nativeStatusMove(writeChild, 3, tc.actor, status, fields)
			fields["parent"], fields["changed"] = nil, []string{"parent"}
			delete(fields, "legion_label_change")
			later := nativeStatusMove(writeChild, 4, tc.actor, status, fields)
			r := newParentRootOrderRig(t, []json.RawMessage{park, later})
			at := phase.Implementing
			if tc.verifying {
				at = phase.Verifying
			}
			r.seedActiveSource(at)
			members := []receiptMember{
				{key: resumed, tree: writeChild, parent: writeChild, generation: 2, receipt: true},
				{key: untouched, tree: writeChild, parent: writeChild, generation: 1},
				{key: resumedRoot, tree: resumedRoot, parent: unrecorded, generation: 2, receipt: true},
				{key: closedRoot, tree: closedRoot, parent: writeChild, generation: 1, closed: true, receipt: true},
				{key: resumedBelow, tree: closedRoot, parent: closedRoot, generation: 2, receipt: true},
				{key: untouchedBelow, tree: closedRoot, parent: closedRoot, generation: 1},
				{key: untouchedUnderRoot, tree: resumedRoot, parent: resumedRoot, generation: 1},
			}
			flows := map[string]int64{}
			receiptAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			for _, member := range members {
				flows[member.key] = r.seedReceiptMember(member, receiptAt)
			}
			r.board.children = map[string][]dispatch.IssueSummary{
				writeChild: {
					{Key: resumed, Status: "in_progress", Parent: new(writeChild)},
					{Key: untouched, Status: "in_progress", Parent: new(writeChild)},
					{Key: unrecorded, Status: "in_progress", Parent: new(writeChild)},
					{Key: closedRoot, Status: record.DoneStatus, Parent: new(writeChild)},
				},
				unrecorded:  {{Key: resumedRoot, Status: "in_progress", Parent: new(unrecorded)}},
				resumedRoot: {{Key: untouchedUnderRoot, Status: "in_progress", Parent: new(resumedRoot)}},
				closedRoot: {
					{Key: resumedBelow, Status: "in_progress", Parent: new(closedRoot)},
					{Key: untouchedBelow, Status: "in_progress", Parent: new(closedRoot)},
				},
			}
			asker := record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo", Requester: record.RequesterPerson,
				Person: nativePerson.ID, Operation: "receipt-safety-pending-todo"}
			recordOwnWriteIn(t, r.w.pool, asker)
			r.show(4)
			transport := errors.New("the page after the receipt-bearing stop failed")
			r.board.pageRead = func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
				if after >= 3 {
					return dispatch.EventPage{}, transport
				}
				return dispatch.EventPage{Events: []json.RawMessage{park}, Last: 3, More: true}, nil
			}
			preserved := func() {
				t.Helper()
				if got := readIssue(t, r.w.pool, unrecorded); got != nil {
					t.Fatalf("the intermediate %s is recorded as %+v, want Dispatch alone to show it", unrecorded, got)
				}
				for _, member := range members {
					if member.receipt {
						r.requireReceiptKept(member, flows[member.key], receiptAt)
					}
				}
			}
			held := func(cursor, sourceReceipt, openReceipt int64, parent string) {
				t.Helper()
				got := readIssue(t, r.w.pool, writeChild)
				var actor string
				var fence int64
				var receipts int
				if err := r.w.pool.QueryRow(ctx, `select stop_actor,
					coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $1), 0),
					(select count(*) from issue_stops_seen where by_key = $1) from issues where key = $1`,
					writeChild).Scan(&actor, &fence, &receipts); err != nil {
					t.Fatal(err)
				}
				effects := r.safetyEffectsOf(writeChild, 0)
				wantSuspensions, wantReceipts := 1, 4
				if tc.verifying {
					wantSuspensions = 0
				}
				if openReceipt != 0 {
					wantReceipts += 3
				}
				if sourceReceipt != 0 {
					wantReceipts++
				}
				if got.StoppedBy != writeChild || got.StopSeq != 3 || got.Generation != 1 || got.ReadmittedGeneration != 0 ||
					got.ReadmittedSeq != 0 || got.Tree != writeChild || got.LastDispatchSeq != cursor ||
					(got.Parent == nil) != (parent == "") || got.Parent != nil && *got.Parent != parent ||
					actor != record.StopActorOf(tc.actor.Kind, tc.actor.ID, tc.controller) || fence != sourceReceipt || receipts != wantReceipts ||
					effects.ends == 0 || effects.suspensions != wantSuspensions || r.starts() != 0 {
					t.Fatalf("source custody = %+v actor=%q receipt=%d total receipts=%d effects=%+v, want cursor=%d parent=%q receipt=%d total=%d",
						got, actor, fence, receipts, effects, cursor, parent, sourceReceipt, wantReceipts)
				}
				if cursor == 2 && (got.Status != "in_progress" || got.DispatchStatus != "in_progress") {
					t.Fatalf("the partial history moved the source to %s/%s, want its recorded in_progress/in_progress", got.Status, got.DispatchStatus)
				}
				for _, key := range []string{untouched, untouchedBelow, untouchedUnderRoot} {
					member := readIssue(t, r.w.pool, key)
					var seq int64
					if err := r.w.pool.QueryRow(ctx, `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0)`,
						key, writeChild).Scan(&seq); err != nil {
						t.Fatal(err)
					}
					effects := r.safetyEffectsOf(key, flows[key])
					if member.StoppedBy != writeChild || member.Generation != 1 || member.ReadmittedGeneration != 0 || member.Phase != phase.Done ||
						seq != openReceipt || effects.released == 0 || effects.suspensions != 1 || !effects.flowEnded || !effects.woken {
						t.Fatalf("untouched member %s = %+v receipt=%d effects=%+v, want it stopped, released, suspended once and woken with receipt=%d",
							key, member, seq, effects, openReceipt)
					}
				}
			}
			preserved()
			for range 2 {
				if err := r.deliver(4); !errors.Is(err, transport) {
					t.Fatalf("the partial-history attempt returned %v, want its later-page error", err)
				}
				preserved()
				held(2, 0, 0, writeRoot)
				if r.marks(3) || r.marks(4) {
					t.Fatal("the partial history spent the stop or parent event")
				}
				r.requirePendingTodo(asker)
			}
			r.board.pageRead = nil
			settledReceipt := int64(3)
			if tc.actor == nativeManager {
				settledReceipt = 0
			}
			for range 2 {
				if err := r.deliver(4); err != nil {
					t.Fatalf("the complete interval and its replay: %v", err)
				}
				preserved()
				held(4, settledReceipt, 3, "")
				if !r.marks(3) || !r.marks(4) {
					t.Fatal("the complete history did not process the original stop and parent events")
				}
			}
		})
	}
}

func TestAManagingParentsParkReleasesTheIndependentRootItLeavesUnmarked(t *testing.T) {
	t.Parallel()
	const resumed, resumedRoot, untouched = "CAPTURE-874", "CAPTURE-876", "CAPTURE-875"
	for _, tc := range []struct {
		name    string
		members []receiptMember
	}{
		{name: "no open descendants"},
		{name: "every descendant already has the receipt", members: []receiptMember{
			{key: resumed, tree: writeChild, parent: writeChild, generation: 2, receipt: true},
			{key: resumedRoot, tree: resumedRoot, parent: writeChild, generation: 2, receipt: true},
		}},
		{name: "a newly reached descendant", members: []receiptMember{
			{key: untouched, tree: writeChild, parent: writeChild, generation: 1},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			park := nativeStatusMove(writeChild, 3, nativeManager, "backlog",
				map[string]any{"parent": writeRoot, "rank": "B", "status_role": "managing_parent"})
			later := parentRootOrderMove(4, nativePerson, "backlog", "", "parent")
			r := newParentRootOrderRig(t, []json.RawMessage{park, later})
			run := r.seedMemberRun(r.seedActiveSource(phase.Implementing))
			flows := map[string]int64{}
			receiptAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			var children []dispatch.IssueSummary
			for _, member := range tc.members {
				flows[member.key] = r.seedReceiptMember(member, receiptAt)
				children = append(children, dispatch.IssueSummary{Key: member.key, Status: "in_progress", Parent: new(member.parent)})
			}
			r.board.children = map[string][]dispatch.IssueSummary{writeChild: children}
			asker := record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo", Requester: record.RequesterPerson,
				Person: nativePerson.ID, Operation: "managing-park-pending-todo"}
			recordOwnWriteIn(t, r.w.pool, asker)
			r.show(4)
			transport := errors.New("the page after the managing parent's park failed")
			r.board.pageRead = func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
				if after >= 3 {
					return dispatch.EventPage{}, transport
				}
				return dispatch.EventPage{Events: []json.RawMessage{park}, Last: 3, More: true}, nil
			}
			before := r.safetyEffectsOf(writeChild, run)
			var queuedID int64
			var queuedPayload string
			var left safetyEffects
			spared := func(cursor int64, status, parent string) {
				t.Helper()
				got, effects := readIssue(t, r.w.pool, writeChild), r.safetyEffectsOf(writeChild, run)
				var actor string
				var receipts int
				if err := r.w.pool.QueryRow(t.Context(), `select stop_actor, (select count(*) from issue_stops_seen where by_key = $1)
					from issues where key = $1`, writeChild).Scan(&actor, &receipts); err != nil {
					t.Fatal(err)
				}
				wantReceipts := 0
				for _, member := range tc.members {
					if member.receipt || cursor == 4 {
						wantReceipts++
					}
				}
				if got.StoppedBy != "" || got.StopSeq != 0 || actor != "" || receipts != wantReceipts {
					t.Fatalf("the managing parent's park held its own child: %+v actor=%q receipts=%d, want no mark and %d descendant receipts",
						got, actor, receipts, wantReceipts)
				}
				if got.Generation != 1 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 || got.Tree != writeChild || got.Phase != phase.Done ||
					got.Status != status || got.DispatchStatus != status || got.LastDispatchSeq != cursor || intake.ParentKey(got.Parent) != parent || r.starts() != 0 {
					t.Fatalf("the parked source = %+v starts=%d, want generation 1 out of the workflow at %s, cursor %d and parent %q with no start",
						got, r.starts(), status, cursor, parent)
				}
				if effects.ends != left.ends || effects.released != left.released || effects.suspensions != left.suspensions || !effects.flowEnded {
					t.Fatalf("the parked source left again: effects=%+v, want the first leave's %+v", effects, left)
				}
				for _, member := range tc.members {
					if member.receipt {
						r.requireReceiptKept(member, flows[member.key], receiptAt)
						continue
					}
					got, effects := readIssue(t, r.w.pool, member.key), r.safetyEffectsOf(member.key, flows[member.key])
					var receipt int64
					if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen
						where issue = $1 and by_key = $2), 0)`, member.key, writeChild).Scan(&receipt); err != nil {
						t.Fatal(err)
					}
					wantReceipt := int64(0)
					if cursor == 4 {
						wantReceipt = 3
					}
					if got.StoppedBy != writeChild || got.Phase != phase.Done || effects.released == 0 ||
						effects.suspensions != 1 || !effects.flowEnded || receipt != wantReceipt {
						t.Fatalf("newly reached descendant = %+v effects=%+v receipt=%d, want released once with receipt %d",
							got, effects, receipt, wantReceipt)
					}
				}
				if queuedID != 0 {
					var payload string
					if err := r.w.pool.QueryRow(t.Context(), `select payload::text from outbox where id = $1`, queuedID).Scan(&payload); err != nil {
						t.Fatalf("the queued authorized todo was lost: %v", err)
					}
					if payload != queuedPayload {
						t.Fatalf("the queued authorized todo changed: %s, want %s", payload, queuedPayload)
					}
				}
			}
			for read := range 2 {
				if err := r.deliver(4); !errors.Is(err, transport) {
					t.Fatalf("the partial-history attempt returned %v, want its later-page error", err)
				}
				if read == 0 {
					left = r.safetyEffectsOf(writeChild, run)
					if !left.flowEnded || left.released <= before.released || left.suspensions != before.suspensions+1 {
						t.Fatalf("the partial history left the parked source running: effects=%+v, before the park %+v, want its flow run ended, its implementer released and one suspension",
							left, before)
					}
					row, err := record.NewOutboxRow(writeChild, record.PersonHandoverStatusWrite("todo", "backlog"), receiptAt)
					if err != nil {
						t.Fatal(err)
					}
					if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
						var err error
						queuedID, err = r.w.records.EnqueueID(ctx, tx, row)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if err := r.w.pool.QueryRow(t.Context(), `select payload::text from outbox where id = $1`, queuedID).Scan(&queuedPayload); err != nil {
						t.Fatal(err)
					}
				}
				spared(2, "in_progress", writeRoot)
				if r.marks(3) || r.marks(4) {
					t.Fatal("the partial history spent the park or parent event")
				}
				r.requirePendingTodo(asker)
			}
			r.board.pageRead = nil
			for range 2 {
				if err := r.deliver(4); err != nil {
					t.Fatalf("the complete interval and its replay: %v", err)
				}
				spared(4, "backlog", "")
				if !r.marks(3) || !r.marks(4) {
					t.Fatal("the complete history did not process the original park and parent events")
				}
			}
		})
	}
}

func TestASafetyParkReleasesAnUntouchedDescendantOfAnAlreadyHeldRoot(t *testing.T) {
	t.Parallel()
	const resumed, untouched = "CAPTURE-874", "CAPTURE-875"
	todo := parentRootOrderMove(3, nativePerson, "todo", writeRoot, "status")
	park := parentRootOrderMove(4, nativePerson, "backlog", writeRoot, "status")
	later := parentRootOrderMove(5, nativePerson, "backlog", writeRoot, "title")
	r := newParentRootOrderRig(t, []json.RawMessage{todo, park, later})
	r.held(2, 2, writeRoot)
	flows := map[string]int64{}
	for _, member := range []struct {
		key        string
		generation uint64
	}{{key: resumed, generation: 2}, {key: untouched, generation: 1}} {
		issue := record.Issue{Key: member.key, Tree: writeChild, Parent: new(writeChild), Project: "CAPTURE", Title: member.key,
			Phase: phase.Implementing, Generation: member.generation, Status: "in_progress", DispatchStatus: "in_progress",
			LastDispatchSeq: 4, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		putOutboxIssue(t, r.w.pool, r.w.records, issue)
		flows[member.key] = r.seedMemberRun(issue)
	}
	r.seedStopReceipt(resumed, 4, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	r.board.children = map[string][]dispatch.IssueSummary{writeChild: {
		{Key: resumed, Status: "in_progress", Parent: new(writeChild)},
		{Key: untouched, Status: "in_progress", Parent: new(writeChild)},
	}}
	r.show(5)
	transport := errors.New("the page after the later park failed")
	r.board.pageRead = func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
		if after >= 4 {
			return dispatch.EventPage{}, transport
		}
		return dispatch.EventPage{Events: []json.RawMessage{todo, park}, Last: 4, More: true}, nil
	}
	before := r.safetyEffectsOf(writeChild, 0)
	custody := func(cursor int64) {
		t.Helper()
		r.held(cursor, 4, writeRoot)
		source, again := readIssue(t, r.w.pool, writeChild), r.safetyEffectsOf(writeChild, 0)
		if source.Status != "backlog" || source.DispatchStatus != "backlog" || source.Phase != phase.Done || source.LingerUntil != nil ||
			again.ends != before.ends || again.suspensions != before.suspensions {
			t.Fatalf("the already-held source left again: %+v effects=%+v, want it at backlog with no linger and effects %+v", source, again, before)
		}
		running, kept := readIssue(t, r.w.pool, resumed), r.safetyEffectsOf(resumed, flows[resumed])
		if running.StoppedBy != "" || running.Generation != 2 || running.Phase != phase.Implementing ||
			kept.ends != 0 || kept.suspensions != 0 || kept.flowEnded {
			t.Fatalf("the member that took the later park and runs again changed: %+v effects=%+v", running, kept)
		}
		member, effects := readIssue(t, r.w.pool, untouched), r.safetyEffectsOf(untouched, flows[untouched])
		if member.StoppedBy != writeChild || member.Generation != 1 || member.ReadmittedGeneration != 0 || member.Phase != phase.Done ||
			effects.released == 0 || effects.suspensions != 1 || !effects.flowEnded || !effects.woken {
			t.Fatalf("the untouched descendant of the already-held source = %+v effects=%+v, want it stopped, released, suspended once and woken",
				member, effects)
		}
	}
	for range 2 {
		if err := r.deliver(5); !errors.Is(err, transport) {
			t.Fatalf("the partial-history attempt returned %v, want its later-page error", err)
		}
		custody(2)
		var receipts int
		if err := r.w.pool.QueryRow(t.Context(), `select count(*) from issue_stops_seen where by_key = $1`, writeChild).Scan(&receipts); err != nil {
			t.Fatal(err)
		}
		if receipts != 1 || r.marks(3) || r.marks(4) || r.marks(5) {
			t.Fatalf("the partial history spent the later park: receipts=%d todo=%t park=%t title=%t, want only the resumed member's receipt",
				receipts, r.marks(3), r.marks(4), r.marks(5))
		}
	}
	r.board.pageRead = nil
	for range 2 {
		if err := r.deliver(5); err != nil {
			t.Fatalf("the complete interval and its replay: %v", err)
		}
		custody(5)
		var receipt int64
		if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen
			where issue = $1 and by_key = $2), 0)`, untouched, writeChild).Scan(&receipt); err != nil {
			t.Fatal(err)
		}
		if receipt != 4 {
			t.Fatalf("the settled later park left its released descendant's receipt at %d, want 4", receipt)
		}
		if !r.marks(3) || !r.marks(4) || !r.marks(5) {
			t.Fatalf("the complete history left an original event unprocessed: todo=%t park=%t title=%t", r.marks(3), r.marks(4), r.marks(5))
		}
	}
}
