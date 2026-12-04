package admit

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statusOrderCase describes the two caller requests and the intervening person's move.
type statusOrderCase struct {
	// name labels this set of schedules.
	name string
	// first is the request whose send races its drop.
	first intake.StatusCallIssue
	// second is the later request.
	second intake.StatusCallIssue
	// person is the issue the person's stop and return move.
	person string
}

// statusOrderEvent identifies one event in a schedule.
type statusOrderEvent string

const (
	orderCall   statusOrderEvent = "call"
	orderSend   statusOrderEvent = "send"
	orderDrop   statusOrderEvent = "drop"
	orderOption statusOrderEvent = "old-option-step"
	orderAnswer statusOrderEvent = "answer"
	orderLater  statusOrderEvent = "later-steps"
	orderPerson statusOrderEvent = "person-stop-return"
	orderDaemon statusOrderEvent = "daemon-move"
	// allStatusOrders requests every legal schedule instead of a deterministic sample.
	allStatusOrders = "LEGION_ALL_STATUS_ORDERINGS"
)

// TestStatusCallOrderings runs the linear extensions of the causal order, not wall-clock races.
// A send after a drop cannot start a request. A request sent before it can keep committing steps
// and answer after it. In particular later-steps can be before, between, or after the old option
// and named steps. Each step has its own commit and echo; the old request keeps its original plan.
func TestStatusCallOrderings(t *testing.T) {
	t.Parallel()
	all := os.Getenv(allStatusOrders) == "1"
	cases := []statusOrderCase{
		{"plain", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"}, intake.StatusCallIssue{Key: ownerChild, Status: "icebox"}, ownerChild},
		{"children_include", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}, intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}, ownerChild},
		{"children_unlink", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.UnlinkArgument}, intake.StatusCallIssue{Key: ownerRoot, Status: "icebox", Children: intake.IncludeArgument}, ownerChild},
		{"parent_include", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument}, intake.StatusCallIssue{Key: ownerChild, Status: "icebox"}, ownerRoot},
	}
	for _, tc := range cases {
		for _, answer := range []string{"taken", "parent-rule", "for-good"} {
			t.Run(tc.name+"/"+answer, func(t *testing.T) {
				t.Parallel()
				orders := statusOrders(tc.first.Children != "" || tc.first.Parent != "")
				count := len(orders)
				if !all {
					orders = sampleStatusOrders(orders)
				}
				t.Logf("running %d of %d orderings", len(orders), count)
				for _, order := range orders {
					t.Run(strings.Join(order, "."), func(t *testing.T) {
						runStatusOrder(t, tc, answer, order)
					})
				}
			})
		}
	}
}

// statusOrders lists every legal schedule, including an option step when option is true.
func statusOrders(option bool) [][]string {
	events := []statusOrderEvent{orderCall, orderSend, orderDrop, orderLater, orderAnswer, orderPerson, orderDaemon}
	after := map[statusOrderEvent]statusOrderEvent{
		orderSend: orderCall, orderDrop: orderCall, orderLater: orderDrop, orderAnswer: orderSend,
	}
	if option {
		events = append(events, orderOption)
		after[orderOption], after[orderAnswer] = orderSend, orderOption
	}
	var orders [][]string
	used := make(map[statusOrderEvent]bool)
	var extend func([]string)
	extend = func(prefix []string) {
		if len(prefix) == len(events) {
			orders = append(orders, slices.Clone(prefix))
			return
		}
		for _, event := range events {
			if used[event] || after[event] != "" && !used[after[event]] {
				continue
			}
			used[event] = true
			extend(append(prefix, string(event)))
			delete(used, event)
		}
	}
	extend(make([]string, 0, len(events)))
	return orders
}

// sampleStatusOrders keeps witnesses for each event's earliest and latest
// positions, and for races that require a particular pair of events to cross.
func sampleStatusOrders(orders [][]string) [][]string {
	first, last := map[string]int{}, map[string]int{}
	for i, order := range orders {
		for j, event := range order {
			if n, ok := first[event]; !ok || j < slices.Index(orders[n], event) {
				first[event] = i
			}
			if n, ok := last[event]; !ok || j > slices.Index(orders[n], event) {
				last[event] = i
			}
		}
	}
	keep := map[int]bool{}
	for _, indexes := range []map[string]int{first, last} {
		for _, i := range indexes {
			keep[i] = true
		}
	}
	for _, race := range []string{
		"call.send.drop.answer.later-steps.person-stop-return.daemon-move",
		"call.person-stop-return.send.drop.later-steps.answer.daemon-move",
		"call.send.person-stop-return.drop.old-option-step.answer.later-steps.daemon-move",
		"call.person-stop-return.send.old-option-step.answer.drop.later-steps.daemon-move",
		"call.send.person-stop-return.old-option-step.answer.drop.later-steps.daemon-move",
		"call.send.drop.old-option-step.answer.later-steps.person-stop-return.daemon-move",
		"call.send.drop.later-steps.old-option-step.answer.person-stop-return.daemon-move",
		"call.send.old-option-step.drop.later-steps.answer.person-stop-return.daemon-move",
	} {
		if i := slices.IndexFunc(orders, func(o []string) bool { return strings.Join(o, ".") == race }); i >= 0 {
			keep[i] = true
		}
	}
	var sample [][]string
	for _, i := range slices.Sorted(maps.Keys(keep)) {
		sample = append(sample, orders[i])
	}
	return sample
}

// orderIssue is the simulated Dispatch status, parent, and sequence of an issue.
type orderIssue struct {
	// status is the issue's current Dispatch status.
	status string
	// parent is the issue's current Dispatch parent, empty when detached.
	parent string
	// seq counts all events.
	seq int64
	// humanSeq is the sequence of the latest status change by a person.
	humanSeq int64
}

// orderStep is one simulated Dispatch status write or unlink on key.
type orderStep struct {
	// key is the issue this step writes.
	key string
	// status is the intended status of a step that does not unlink.
	status string
	// unlink reports whether the step detaches the issue.
	unlink bool
}

// orderRequest holds a caller's queued row, original step plan, and observed result.
type orderRequest struct {
	// key is the issue the caller named.
	key string
	// row is the queued request, or zero if none was queued.
	row ansRow
	// plan is the simulated Dispatch state when the request started.
	plan map[string]orderIssue
	// steps is the request's original step order.
	// changes carries the status and sequence of each successful Dispatch step.
	changes []record.StatusObservation
	// attempt numbers requests sent under the same row.
	attempt int
	steps   []orderStep
	// refusal is the simulated refusal or the reason the request was never sent.
	refusal string
	// written reports whether Dispatch committed any step.
	written bool
	// rejected reports whether admission refused the request synchronously.
	rejected bool
	// dropped reports whether the daemon dropped the row before it finished.
	dropped bool
	// finished reports whether the row's answer was applied.
	finished bool
}

// statusOrderRig runs one schedule against real admission and a simulated Dispatch.
type statusOrderRig struct {
	*ownerRig
	// dispatch holds the current simulated Dispatch state.
	dispatch map[string]orderIssue
	// rootRuns tracks roots whose tasks must be stopped when they leave work.
	rootRuns map[string]bool
	// lastRow is the last outbox row checked for a start.
	lastRow int64
}

// runStatusOrder applies each event and checks the invariants during and after delivery.
func runStatusOrder(t *testing.T, tc statusOrderCase, answer string, order []string) {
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
	if tc.first.Parent != "" {
		// The parent option must have a parent to bring back, not just a flag on a plain write.
		r.person(ownerChild, "backlog")
		r.person(ownerRoot, "backlog")
	}
	r.lastRow = irrLastID(t, rig)
	var first, second orderRequest
	for _, event := range order {
		switch statusOrderEvent(event) {
		case orderCall:
			first = r.call("first", tc.first)
		case orderSend:
			r.send(&first)
		case orderDrop:
			second = r.call("second", tc.second)
		case orderOption:
			if len(first.steps) > 1 {
				r.step(&first, first.steps[0])
			}
		case orderAnswer:
			r.namedStep(&first, answer)
			// Replan a live request over another issue's move, but not after a
			// drop or when a person's move has overtaken the named issue's fence.
			if first.refusal == "changed" && r.queued(&first) && r.dispatch[first.key].humanSeq <= first.row.write.ObservedSeq {
				first.refusal = ""
				r.send(&first)
				if len(first.steps) > 1 {
					r.step(&first, first.steps[0])
					r.checkPass("retry-option-step")
				}
				r.namedStep(&first, answer)
			}
			r.answer(&first)
		case orderLater:
			r.send(&second)
			for _, step := range second.steps {
				r.step(&second, step)
				r.checkPass(event + ":" + step.key)
			}
			r.answer(&second)
		case orderPerson:
			r.person(tc.person, "icebox")
			r.checkPass("person-stop")
			r.person(tc.person, "todo")
		case orderDaemon:
			// A daemon-owned plain phase write is neither caller's decision. The fake
			// Dispatch takes it only if it obeys the parent rule, just like a PATCH.
			key := tc.person
			if r.permits(key, "testing") && r.dispatch[key].status != "testing" {
				r.echo(key, "testing")
				v := r.dispatch[key]
				v.status, v.seq = "testing", v.seq+1
				r.dispatch[key] = v
			}
		}
		r.checkPass(event)
	}
	r.drain()
	r.checkFinal(first, second)
}

// call applies the caller's status request at the simulated sequence and finds its queued row.
func (r *statusOrderRig) call(id string, request intake.StatusCallIssue) orderRequest {
	r.t.Helper()
	request.Seq = r.dispatch[request.Key].seq
	before := irrLastID(r.t, r.ownerRig)
	out := orderRequest{key: request.Key, rejected: ansCall(r.t, r.ownerRig, id, request) != nil}
	for _, row := range ansStatusRows(r.t, r.ownerRig, request.Key) {
		if row.id > before && row.write.Call == string(intake.SetStatusCall) {
			out.row = row
		}
	}
	return out
}

// queued reports whether the request's row still exists.
func (r *statusOrderRig) queued(req *orderRequest) bool {
	r.t.Helper()
	return req.row.id != 0 && slices.ContainsFunc(ansStatusRows(r.t, r.ownerRig, req.key), func(row ansRow) bool { return row.id == req.row.id })
}

// send captures the step plan from the simulated Dispatch when the row can start.
func (r *statusOrderRig) send(req *orderRequest) {
	r.t.Helper()
	if !r.queued(req) {
		return
	}
	write := req.row.write
	req.steps = nil
	req.changes = nil
	req.plan = maps.Clone(r.dispatch)
	if write.TracksCount {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			fence, err := record.ReadFence(r.t.Context(), tx, record.NewStore(), req.key, false)
			if err != nil {
				r.t.Fatal(err)
			}
			if record.LateAt(fence, write) {
				req.refusal = "late-unsent"
			}
		})
		if req.refusal == "late-unsent" {
			return
		}
	}
	var expected = r.dispatch[req.key].seq
	if write.CallFenced() && r.dispatch[req.key].humanSeq > write.ObservedSeq {
		expected = write.ObservedSeq // Dispatch refuses the write at the caller's reading.
	}
	if !write.HasOption() && expected == r.dispatch[req.key].seq && write.Status == r.dispatch[req.key].status {
		req.written = true
		return // A PATCH is not sent if Dispatch already shows the target.
	}
	req.attempt++
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(r.t.Context(), `update outbox set lease_token = 'test-send',
			lease_until = now() + interval '1 hour' where id = $1`, req.row.id); err != nil {
			r.t.Fatal(err)
		}
		body := fmt.Appendf(nil, `{"status":%q,"expected_sequence":%d,"include_children":%t,"include_parent":%t,"unlink_children":%t}`,
			write.Status, expected, write.IncludeChildren, write.IncludeParent, write.UnlinkChildren)
		if err := record.NewStore().PutOutboxAttempt(r.t.Context(), tx, req.row.id, "test-send", record.OutboxAttempt{Number: req.attempt, Body: body}); err != nil {
			r.t.Fatal(err)
		}
	})
	if expected != r.dispatch[req.key].seq {
		req.refusal = "changed"
		return
	}
	child, root := r.dispatch[ownerChild], r.dispatch[ownerRoot]
	switch {
	case write.IncludeChildren && child.parent == req.key && record.InWorkStatus(child.status):
		req.steps = append(req.steps, orderStep{key: ownerChild, status: write.Status})
	case write.UnlinkChildren && child.parent == req.key:
		req.steps = append(req.steps, orderStep{key: ownerChild, unlink: true})
	case write.IncludeParent && child.parent == ownerRoot && !record.InWorkStatus(root.status):
		req.steps = append(req.steps, orderStep{key: ownerRoot, status: "in_progress"})
	}
	req.steps = append(req.steps, orderStep{key: req.key, status: write.Status})
}

// namedStep runs the named issue's final step or records its refusal.
func (r *statusOrderRig) namedStep(req *orderRequest, answer string) {
	r.t.Helper()
	if len(req.steps) == 0 || req.refusal != "" {
		return
	}
	if answer != "taken" {
		// Dispatch can refuse the named step after committing the option step.
		req.refusal = answer
		return
	}
	r.step(req, req.steps[len(req.steps)-1])
}

// step is fake Dispatch, not a mutation of the daemon record. A conflicting step stops the
// request, but leaves the commits of its earlier steps. A successful step's echo is delivered
// immediately, before the HTTP answer (so applying its reply entry again would be a no-op).
func (r *statusOrderRig) step(req *orderRequest, step orderStep) {
	r.t.Helper()
	if req.refusal != "" {
		return
	}
	v := r.dispatch[step.key]
	if v.seq != req.plan[step.key].seq || r.dispatch[req.key].seq != req.plan[req.key].seq {
		req.refusal = "changed"
		return
	}
	if !step.unlink && !r.permits(step.key, step.status) {
		req.refusal = "parent-rule"
		return
	}
	if step.key == req.key {
		req.written = true
	}
	if step.unlink {
		v.parent = ""
	} else if v.status == step.status {
		return
	} else {
		v.status = step.status
	}
	v.seq++
	r.dispatch[step.key] = v
	req.changes = append(req.changes, record.StatusObservation{MovedStatus: record.MovedStatus{Issue: step.key, Status: v.status}, Seq: v.seq})
	got := issue(r.t, r.pool, step.key)
	r.applyEvent(fmt.Sprintf("echo-%s-%d", step.key, v.seq), intake.DispatchIssue{
		Key: step.key, ResolvedRepo: got.Repo, Seq: v.seq, Type: "issue.updated", Status: v.status,
		Title: got.Title, Rank: got.Rank, Parent: v.parent, HandedOver: got.HandedOver, DaemonActor: true,
	})
}

// permits checks whether a simulated status move satisfies the parent rule.
func (r *statusOrderRig) permits(key, status string) bool {
	if record.InWorkStatus(status) {
		parent := r.dispatch[key].parent
		return parent == "" || record.InWorkStatus(r.dispatch[parent].status)
	}
	return r.dispatch[ownerChild].parent != key || !record.InWorkStatus(r.dispatch[ownerChild].status)
}

// person applies a person's move when it changes the status and satisfies the parent rule.
func (r *statusOrderRig) person(key, status string) {
	r.t.Helper()
	v := r.dispatch[key]
	if v.status == status || !r.permits(key, status) {
		return
	}
	fact := r.write(key, status, "")
	v.status, v.seq, v.humanSeq = status, fact.Seq, fact.Seq
	r.dispatch[key] = v
}

// answer applies the simulated response, settles the counts, and finishes the row.
func (r *statusOrderRig) answer(req *orderRequest) {
	r.t.Helper()
	if req.plan == nil {
		return
	}
	// The answer of a dropped row still goes through the workflow; it must not
	// settle any count the dropped row no longer owns.
	req.dropped = !r.queued(req)
	req.finished = true
	row, w := req.row.id, req.row.write
	if !req.dropped && req.attempt > 0 {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutOutboxAttempt(r.t.Context(), tx, row, "test-send", record.OutboxAttempt{Number: req.attempt}); err != nil {
				r.t.Fatal(err)
			}
		})
	}
	var shown []record.StatusObservation
	if w.TracksCount {
		observe := func(key string) {
			for _, change := range req.changes {
				if change.Issue == key {
					shown = append(shown, change)
					return
				}
			}
			remote := r.dispatch[key]
			shown = append(shown, record.StatusObservation{MovedStatus: record.MovedStatus{Issue: key, Status: remote.status}, Seq: remote.seq})
		}
		observe(req.key)
		if w.Moved != nil {
			for _, moved := range *w.Moved {
				observe(moved.Issue)
			}
		}
	}
	var undo []record.MovedStatus
	if w.Moved != nil && !w.TracksCount {
		for _, moved := range *w.Moved {
			if record.OutOfWorkflow(r.dispatch[moved.Issue].status) != record.OutOfWorkflow(moved.Status) {
				undo = append(undo, moved)
			}
		}
	}
	switch req.refusal {
	case "late-unsent":
		ansFact(r.t, r.ownerRig, fmt.Sprintf("status-moved:%s:%d", req.key, row), intake.MovedSettled{
			Issue: req.key, Row: row, Unsent: true,
		})
	case "parent-rule", "changed":
		code := "PARENT_STATUS_CONFLICT"
		if req.refusal == "changed" {
			code = "ISSUE_CHANGED"
		}
		ansFact(r.t, r.ownerRig, fmt.Sprintf("status-refused:%s:%d", req.key, row), intake.StatusRefused{
			Issue: req.key, Row: row, Code: code, Generation: w.Generation, Entry: w.Entry, Returns: w.Returns,
			Status: w.Status, Seq: w.ObservedSeq, Call: w.Call, Controller: w.Controller, Undo: undo, Shown: shown,
		})
	default:
		if len(shown) != 0 || len(undo) != 0 || req.refusal != "" || w.UnlinkChildren {
			ansFact(r.t, r.ownerRig, fmt.Sprintf("status-moved:%s:%d", req.key, row), intake.MovedSettled{
				Issue: req.key, Row: row, Undo: undo, Shown: shown, Kept: req.refusal == "",
			})
		}
	}
	r.finish(req.key, row)
}

// finish removes only the answered row. A bulk finish would delete a newer caller's pending row.
func (r *statusOrderRig) finish(key string, id int64) {
	r.t.Helper()
	rows := ansStatusRows(r.t, r.ownerRig, key)
	if len(rows) == 1 && rows[0].id == id {
		r.deliverStatusWrites(key)
	} else if _, err := r.pool.Exec(r.t.Context(), `delete from outbox where id = $1`, id); err != nil {
		r.t.Fatal(err)
	}
}

// drain delivers phase writes and new writes queued in response to a late echo.
func (r *statusOrderRig) drain() {
	r.t.Helper()
	for range 16 {
		worked := false
		for _, key := range []string{ownerRoot, ownerChild} {
			for _, row := range ansStatusRows(r.t, r.ownerRig, key) {
				req := orderRequest{key: key, row: row}
				r.send(&req)
				if req.plan == nil {
					continue // An earlier write in this batch dropped this row.
				}
				if req.refusal == "" {
					shown := r.dispatch[key].status
					if row.write.CallFenced() || shown == row.write.ObservedStatus || shown == row.write.Status || shown == row.write.DispatchStatus {
						for _, step := range req.steps {
							r.step(&req, step)
						}
					}
				}
				r.answer(&req)
				r.checkPass("daemon-outbox-drain")
				worked = true
			}
		}
		if !worked {
			return
		}
	}
	r.t.Fatal("daemon phase writes did not drain")
}

// checkPass checks each newly queued child start against the recorded and simulated ancestor.
func (r *statusOrderRig) checkPass(event string) {
	r.t.Helper()
	for _, row := range irrRowsAfter(r.t, r.ownerRig, r.lastRow) {
		r.lastRow = row.id
		start, ok := row.payload.(record.SuperviseRequest)
		if row.issue != ownerChild || !ok || start.Op != "start" {
			continue
		}
		child, root := issue(r.t, r.pool, ownerChild), issue(r.t, r.pool, ownerRoot)
		if !record.InLegionsWork(child) {
			continue
		}
		if r.dispatch[ownerChild].parent == "" || root.StatusUnlink {
			r.rootRuns[ownerChild] = true
		} else if !record.InLegionsWork(root) {
			r.t.Errorf("%s: invariant 3 after %s: %s started beneath %s; record=%s/%s (owners=%d/%d) Dispatch=%s/%s",
				r.t.Name(), event, child.Key, root.Key, root.Status, child.Status, root.StatusOwner, child.StatusOwner,
				r.dispatch[root.Key].status, r.dispatch[child.Key].status)
		}
	}
}

// checkFinal checks status convergence, released ownership, and exactly the expected caller notices.
func (r *statusOrderRig) checkFinal(first, second orderRequest) {
	r.t.Helper()
	for _, req := range []*orderRequest{&first, &second} {
		if req.row.id != 0 && !req.finished {
			req.dropped = !r.queued(req)
		}
	}
	for _, key := range []string{ownerRoot, ownerChild} {
		got, remote := issue(r.t, r.pool, key), r.dispatch[key]
		if got.Status != remote.status {
			r.t.Errorf("%s: invariant 1: %s record=%s/%s (owner=%d) Dispatch=%s (seq=%d)", r.t.Name(), key, got.Phase, got.Status, got.StatusOwner, remote.status, remote.seq)
		}
		for _, req := range []orderRequest{first, second} {
			if req.dropped && (got.StatusOwner == req.row.id || got.GateMarkOwner == req.row.id) {
				r.t.Errorf("%s: invariant 2: %s record=%s Dispatch=%s still names dropped row %d (status owner=%d, gate owner=%d)",
					r.t.Name(), key, got.Status, remote.status, req.row.id, got.StatusOwner, got.GateMarkOwner)
			}
		}
		if remote.parent != "" && got.HoldsGate && !r.rootRuns[key] {
			r.t.Errorf("%s: invariant 4: %s holds a gate (owner=%d) without a root start; record=%s Dispatch=%s under %s",
				r.t.Name(), key, got.GateMarkOwner, got.Status, remote.status, remote.parent)
		}
	}
	for i, req := range []orderRequest{first, second} {
		if req.rejected || req.written || req.refusal != "" && req.refusal != "late-unsent" {
			continue
		}
		notified := false
		for _, row := range irrRowsAfter(r.t, r.ownerRig, req.row.id) {
			if notice, ok := row.payload.(record.ControllerNotice); ok && row.issue == req.key && notice.Kind == "message-refused" &&
				strings.Contains(notice.Reason, "write "+req.row.write.Status+" on "+req.key) {
				notified = true
				break
			}
		}
		if !notified {
			r.t.Errorf("%s: invariant 5: call %d row %d on %s ended unwritten without refusal or caller notice; record=%s Dispatch=%s",
				r.t.Name(), i+1, req.row.id, req.key, issue(r.t, r.pool, req.key).Status, r.dispatch[req.key].status)
		}
	}
}
