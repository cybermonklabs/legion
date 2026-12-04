package admit

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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

type orderDaemonMove string

const (
	orderPromotion orderDaemonMove = "promotion"
	orderPhaseMove orderDaemonMove = "phase"
	orderClose     orderDaemonMove = "close"
)

// statusOrderCases pairs each legal first call with every distinct target the
// follow-up can name on the same issue. The set_status route allows children
// options only on backlog or icebox and parent=include only on todo.
func statusOrderCases() []statusOrderCase {
	kinds := []struct{ name, key, person, children, parent string }{
		{"plain", ownerChild, ownerChild, "", ""},
		{"children_include", ownerRoot, ownerChild, intake.IncludeArgument, ""},
		{"children_unlink", ownerRoot, ownerChild, intake.UnlinkArgument, ""},
		{"parent_include", ownerChild, ownerRoot, "", intake.IncludeArgument},
	}
	statuses := []string{"backlog", "icebox", "todo"}
	var cases []statusOrderCase
	for _, kind := range kinds {
		for _, from := range statuses {
			if kind.children != "" && from == "todo" || kind.parent != "" && from != "todo" {
				continue
			}
			for _, to := range statuses {
				if from == to {
					continue
				}
				first := intake.StatusCallIssue{Key: kind.key, Status: from, Children: kind.children, Parent: kind.parent}
				second := intake.StatusCallIssue{Key: kind.key, Status: to}
				if to != "todo" {
					second.Children = kind.children
				}
				cases = append(cases, statusOrderCase{kind.name + "/" + from + "_then_" + to, first, second, kind.person})
			}
		}
	}
	cases = append(cases, statusOrderCase{
		"children_unlink/backlog_then_include_icebox",
		intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.UnlinkArgument},
		intake.StatusCallIssue{Key: ownerRoot, Status: "icebox", Children: intake.IncludeArgument},
		ownerChild,
	})
	return cases
}

// TestStatusCallOrderings runs the linear extensions of the causal order, not wall-clock races.
// A send after a drop cannot start a request. A request sent before it can keep committing steps
// and answer after it. In particular later-steps can be before, between, or after the old option
// and named steps. Each step has its own commit and echo; the old request keeps its original plan.
func TestStatusCallOrderings(t *testing.T) {
	t.Parallel()
	all := os.Getenv(allStatusOrders) == "1"
	for ci, tc := range statusOrderCases() {
		orders := statusOrders(tc.first.Children != "" || tc.first.Parent != "")
		sample := sampleStatusOrders(orders)
		for ai, answer := range []string{"taken", "parent-rule", "for-good"} {
			for mi, move := range []orderDaemonMove{orderPromotion, orderPhaseMove, orderClose} {
				t.Run(tc.name+"/"+answer+"/"+string(move), func(t *testing.T) {
					t.Parallel()
					selected := orders
					if !all {
						// The default suite exercises every combination, cycling through the
						// existing deterministic sample instead of multiplying its size.
						selected = sample[(ci+3*ai+mi)%len(sample):][:1]
						if move == orderPhaseMove && (tc.name == "children_include/backlog_then_icebox" ||
							tc.name == "parent_include/todo_then_icebox" && answer == "taken") {
							// Keep the partial include, refusal, and dropped-parent witnesses.
							selected = sample
						}
						if tc.name == "plain/icebox_then_todo" {
							witness := ""
							switch {
							case move == orderPromotion && answer == "taken":
								witness = "call.send.drop.answer.person-stop-return.later-steps.daemon-move"
							case move == orderPhaseMove && answer == "for-good":
								witness = "person-stop-return.call.send.drop.later-steps.daemon-move.answer"
							}
							if witness != "" && strings.Join(selected[0], ".") != witness {
								selected = append(slices.Clone(selected), strings.Split(witness, "."))
							}
						}
					}
					t.Logf("running %d of %d orderings", len(selected), len(orders))
					for _, order := range selected {
						t.Run(strings.Join(order, "."), func(t *testing.T) {
							runStatusOrderWithDaemon(t, tc, answer, order, move)
						})
					}
				})
			}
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
	// detached lists successful unlink steps, even if the child moved again afterward.
	detached []string
	// attempt numbers requests sent under the same row.
	attempt int
	steps   []orderStep
	// refusal is the simulated refusal or the reason the request was never sent.
	refusal string
	// toldAfter separates this refusal's notice from notices for previous attempts.
	toldAfter int64
	// written reports whether the named status decision was satisfied.
	written bool
	// rejected reports whether admission refused the request synchronously.
	rejected bool
	// dropped reports whether the daemon dropped the row before it finished.
	dropped bool
	// skipped says the row ended without a request or a matching read.
	skipped bool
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
	runStatusOrderWithDaemon(t, tc, answer, order, "")
}

// An empty move keeps the direct echo used by the tester's named regressions.
func runStatusOrderWithDaemon(t *testing.T, tc statusOrderCase, answer string, order []string, move orderDaemonMove) {
	t.Helper()
	rig := seedOwnerTree(t, func(tree map[string]*record.Issue) {
		delete(tree, ownerGrandchild)
		delete(tree, ownerSibling)
		delete(tree, ownerNephew)
		if move == orderPromotion {
			// A promotion sees todo at Dispatch before counting in_progress.
			tree[tc.person].Status, tree[tc.person].DispatchStatus = "todo", "todo"
		}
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
	} else if move != "" && tc.first.Status == "todo" {
		r.person(tc.first.Key, "backlog")
	}
	r.lastRow = irrLastID(t, rig)
	var first, second, daemon orderRequest
	laterReady := false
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
			laterReady = true
		case orderPerson:
			r.person(tc.person, "icebox")
			r.checkPass("person-stop")
			r.person(tc.person, "todo")
		case orderDaemon:
			if move != "" {
				daemon = r.daemonMove(tc.person, move)
			} else if key := tc.person; r.permits(key, "testing") && r.dispatch[key].status != "testing" {
				r.echo(key, "testing")
				v := r.dispatch[key]
				v.status, v.seq = "testing", v.seq+1
				r.dispatch[key] = v
			}
		}
		// Later rows on the same issue's lane cannot overtake a row that
		// still exists. A dropped row's already-sent request can still land.
		if laterReady && !r.queued(&first) {
			r.deliver(&second)
			laterReady = false
		}
		if daemon.row.id != 0 {
			switch head := r.statusHead(daemon.key); {
			case head == 0 || head > daemon.row.id:
				daemon = orderRequest{} // A stop dropped it before it could send.
			case head == daemon.row.id:
				r.deliver(&daemon)
				daemon = orderRequest{}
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
	// The controller's todo on an issue in work can be taken locally without a row.
	out.written = !out.rejected && request.Status == "todo" && record.InLegionsWork(issue(r.t, r.pool, request.Key))
	for _, row := range ansStatusRows(r.t, r.ownerRig, request.Key) {
		if row.id > before && row.write.Call == string(intake.SetStatusCall) {
			out.row = row
			out.written = false
		}
	}
	return out
}

// queued reports whether the request's row still exists.
func (r *statusOrderRig) queued(req *orderRequest) bool {
	return r.rowQueued(req.row.id)
}

func (r *statusOrderRig) rowQueued(id int64) bool {
	r.t.Helper()
	if id == 0 {
		return false
	}
	var queued bool
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		var err error
		queued, err = record.NewStore().OutboxQueued(r.t.Context(), tx, id)
		if err != nil {
			r.t.Fatal(err)
		}
	})
	return queued
}

func (r *statusOrderRig) statusHead(key string) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce((
		select id from outbox where issue = $1 and kind = 'dispatch_status' order by id limit 1
	), 0)`, key).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

// send captures the step plan from the simulated Dispatch when the row can start.
func (r *statusOrderRig) send(req *orderRequest) {
	r.t.Helper()
	if !r.queued(req) {
		return
	}
	write := req.row.write
	if r.rowQueued(write.After) {
		return
	}
	req.steps = nil
	req.changes = nil
	req.detached = nil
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
			req.written = false
			return
		}
	}
	remote := r.dispatch[req.key].status
	if !write.CallFenced() && remote != write.ObservedStatus && remote != write.Status &&
		remote != write.DispatchStatus && !(write.Kind == record.CloseStatusRow && record.InWorkStatus(remote)) {
		req.skipped = true
		return
	}
	var expected = r.dispatch[req.key].seq
	if write.CallFenced() && r.dispatch[req.key].humanSeq > write.ObservedSeq {
		expected = write.ObservedSeq // Dispatch refuses the write at the caller's reading.
	}
	if !write.HasOption() && expected == r.dispatch[req.key].seq && write.Status == r.dispatch[req.key].status {
		req.written = true
		return // A PATCH is not sent if Dispatch already shows the target.
	}
	if write.TracksCount && !write.CallFenced() && issue(r.t, r.pool, req.key).StatusOwner != req.row.id {
		req.skipped = true
		return // A phase row cannot send after its count was taken by another writer.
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
	case write.UnlinkChildren && child.parent == req.key && child.status != "done":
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
	r.checkPass("named-step:" + req.key)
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
	if step.status == record.DoneStatus && r.dispatch[ownerChild].parent == step.key && r.dispatch[ownerChild].status != record.DoneStatus {
		req.refusal = "parent-rule"
		return
	}
	if step.key == req.key {
		req.written = true
	}
	if step.unlink {
		v.parent = ""
		req.detached = append(req.detached, step.key)
	} else if v.status == step.status {
		return
	} else {
		v.status = step.status
	}
	v.seq++
	r.dispatch[step.key] = v
	req.changes = append(req.changes, record.StatusObservation{MovedStatus: record.MovedStatus{Issue: step.key, Status: v.status}, Seq: v.seq})
	kind := "issue.updated"
	if v.status == record.DoneStatus {
		kind = "issue.closed"
	}
	got := issue(r.t, r.pool, step.key)
	r.applyEvent(fmt.Sprintf("echo-%s-%d", step.key, v.seq), intake.DispatchIssue{
		Key: step.key, ResolvedRepo: got.Repo, Seq: v.seq, Type: kind, Status: v.status,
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
	r.applyAnswer(req)
	if req.plan != nil {
		r.finish(req.key, req.row.id)
	}
}

// applyAnswer and finish are separate so a later call can drop a row between them.
func (r *statusOrderRig) applyAnswer(req *orderRequest) {
	r.t.Helper()
	if req.plan == nil {
		return
	}
	// The answer of a dropped row still goes through the workflow; it must not
	// settle any count the dropped row no longer owns.
	req.dropped = !r.queued(req)
	req.finished = true
	if req.refusal != "" && req.row.write.Call != "" {
		req.toldAfter = irrLastID(r.t, r.ownerRig)
	}
	row, w := req.row.id, req.row.write
	if !req.dropped && req.attempt > 0 {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutOutboxAttempt(r.t.Context(), tx, row, "test-send", record.OutboxAttempt{Number: req.attempt}); err != nil {
				r.t.Fatal(err)
			}
		})
	}
	var shown []record.StatusObservation
	if w.TracksCount && !req.skipped {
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
	switch {
	case req.skipped:
		if w.TracksCount {
			var moved []record.MovedStatus
			if w.Moved != nil {
				moved = *w.Moved
			}
			ansFact(r.t, r.ownerRig, fmt.Sprintf("status-moved:%s:%d", req.key, row), intake.MovedSettled{
				Issue: req.key, Row: row, Kept: true, Unwritten: true, Undo: moved,
			})
		}
	case req.refusal == "late-unsent":
		ansFact(r.t, r.ownerRig, fmt.Sprintf("status-moved:%s:%d", req.key, row), intake.MovedSettled{
			Issue: req.key, Row: row, Unsent: true,
		})
	case req.refusal == "parent-rule" || req.refusal == "changed":
		if w.Kind == record.CloseStatusRow && req.refusal == "parent-rule" {
			child := fmt.Sprintf("%s (%s)", ownerChild, r.dispatch[ownerChild].status)
			ansFact(r.t, r.ownerRig, fmt.Sprintf("close-refused:%s:%d", req.key, row), intake.CloseRefused{
				Issue: req.key, Generation: w.Generation, Entry: w.Entry, Returns: w.Returns, Children: []string{child},
			})
			break
		}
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
			fact := intake.MovedSettled{Issue: req.key, Row: row, Undo: undo, Shown: shown, Kept: req.refusal == ""}
			if fact.Kept && w.UnlinkChildren && (slices.Contains(req.detached, ownerChild) || r.dispatch[ownerChild].parent == "") {
				fact.Detached = []string{ownerChild}
			}
			id := fmt.Sprintf("status-moved:%s:%d", req.key, row)
			if req.refusal == "for-good" && w.Call != "" {
				r.permanentRefusal(req, id, fact)
			} else {
				ansFact(r.t, r.ownerRig, id, fact)
			}
		}
	}
	if w.Call != "" && req.refusal != "" {
		r.checkNotice(*req)
	}
}

// permanentRefusal runs the production lease/fence-and-notice handler before
// the settle, just as the outbox does. Dispatch's refusal text is simulated.
func (r *statusOrderRig) permanentRefusal(req *orderRequest, id string, fact intake.MovedSettled) {
	r.t.Helper()
	row := record.OutboxRow{ID: req.row.id, Issue: req.key, LeaseToken: "test-send"}
	notice := record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"Dispatch refused a write Legion was making on %s and the daemon will not make it again. The status %s is not set.",
		req.key, req.row.write.Status)}
	tell := func(ctx context.Context, tx pgx.Tx) error {
		_, err := workflow.EnqueueStatusRefusalNotice(ctx, tx, record.NewStore(), row, req.row.write, notice, func() time.Time { return fixedNow })
		return err
	}
	if result, err := intake.ApplyFact(r.t.Context(), r.pool, "outbox", id, fact, intake.FactFollow(tell), r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply permanent refusal of row %d: %+v, %v", row.ID, result.Refusal, err)
	}
}

// daemonMove injects the workflow's own outbox write at the schedule boundary.
// Promotion and a phase move own their count before the send. A close keeps the
// issue at work with PendingClose until the issue.closed echo lands.
func (r *statusOrderRig) daemonMove(key string, move orderDaemonMove) orderRequest {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	if !record.InLegionsWork(got) {
		return orderRequest{}
	}
	status := "testing"
	switch move {
	case orderPromotion:
		rows := ansStatusRows(r.t, r.ownerRig, key)
		if len(rows) > 0 && rows[0].write.Call == "" && rows[0].write.Status == "in_progress" && rows[0].write.TracksCount {
			// The admission pass may already have counted the promotion.
			// Send that row here rather than letting drain send it at the end.
			return orderRequest{key: key, row: rows[0]}
		}
		if got.Status != "todo" {
			return orderRequest{}
		}
		status = "in_progress"
	case orderClose:
		status = record.DoneStatus
	}
	if got.Status == status {
		return orderRequest{}
	}
	before := irrLastID(r.t, r.ownerRig)
	ctx := r.t.Context()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if move == orderClose {
			fence, err := record.ReadFence(ctx, tx, records, key, false)
			if err != nil {
				r.t.Fatal(err)
			}
			got.PendingClose = &record.PendingClose{Generation: fence.Generation, Entry: fence.Entry, Kind: "close_root"}
			if err := records.PutIssue(ctx, tx, got); err != nil {
				r.t.Fatal(err)
			}
			write := record.CloseStatusWrite(status, got.Status, "", fence.Generation)
			if err := record.EnqueueFenced(ctx, tx, records, key, write, fixedNow); err != nil {
				r.t.Fatal(err)
			}
			return
		}
		write := record.OrdinaryStatusWrite(status, got.Status, "")
		got.Status = status
		if err := records.PutIssue(ctx, tx, got); err != nil {
			r.t.Fatal(err)
		}
		if err := r.admission.enqueueCountedStatus(ctx, tx, key, write, fixedNow); err != nil {
			r.t.Fatal(err)
		}
	})
	for _, row := range ansStatusRows(r.t, r.ownerRig, key) {
		if row.id <= before {
			continue
		}
		r.checkPass("daemon-" + string(move) + "-queued")
		return orderRequest{key: key, row: row}
	}
	r.t.Fatalf("daemon %s queued no status row on %s", move, key)
	return orderRequest{}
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

// deliver runs a daemon or replay row to completion at its schedule boundary.
func (r *statusOrderRig) deliver(req *orderRequest) bool {
	r.t.Helper()
	r.send(req)
	if req.plan == nil {
		return false
	}
	for _, step := range req.steps {
		r.step(req, step)
		r.checkPass("outbox:" + step.key)
	}
	r.answer(req)
	r.checkPass("outbox-answer")
	return true
}

// drain delivers phase writes and new writes queued in response to a late echo.
func (r *statusOrderRig) drain() {
	r.t.Helper()
	for range 16 {
		worked := false
		for _, key := range []string{ownerRoot, ownerChild} {
			for _, row := range ansStatusRows(r.t, r.ownerRig, key) {
				req := orderRequest{key: key, row: row}
				worked = r.deliver(&req) || worked
			}
		}
		if !worked {
			return
		}
	}
	r.t.Fatal("daemon phase writes did not drain")
}

// checkPass reads every new start before the next event can change its chain.
// A pending unlink is the one case in which a member can start as a root
// before Dispatch shows it detached.
func (r *statusOrderRig) checkPass(event string) {
	r.t.Helper()
	r.checkOwners(event)
	for _, row := range irrRowsAfter(r.t, r.ownerRig, r.lastRow) {
		r.lastRow = row.id
		start, ok := row.payload.(record.SuperviseRequest)
		if !ok || start.Op != "start" {
			continue
		}
		member := issue(r.t, r.pool, row.issue)
		parent := r.dispatch[member.Key].parent
		if parent == "" || issue(r.t, r.pool, parent).StatusUnlink {
			if record.InLegionsWork(member) {
				r.rootRuns[member.Key] = true
			}
			continue
		}
		for ; parent != ""; parent = r.dispatch[parent].parent {
			ancestor := issue(r.t, r.pool, parent)
			if !record.InLegionsWork(ancestor) {
				r.t.Errorf("%s: invariant 3 after %s: %s started beneath %s; record=%s/%s (owners=%d/%d) Dispatch=%s/%s",
					r.t.Name(), event, member.Key, ancestor.Key, ancestor.Status, member.Status, ancestor.StatusOwner, member.StatusOwner,
					r.dispatch[parent].status, r.dispatch[member.Key].status)
			}
		}
	}
}

// checkOwners finds a stale status or gate owner immediately, even if a later
// event would overwrite the count and make the final record appear correct.
func (r *statusOrderRig) checkOwners(event string) {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select key, status, coalesce(status_owner, 0), coalesce(gate_mark_owner, 0)
		from issues i where
		(status_owner is not null and not exists (select from outbox where id = i.status_owner))
		or (gate_mark_owner is not null and not exists (select from outbox where id = i.gate_mark_owner))
		order by key`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, status string
		var count, gate int64
		if err := rows.Scan(&key, &status, &count, &gate); err != nil {
			r.t.Fatal(err)
		}
		r.t.Errorf("%s: invariant 2 after %s: %s record=%s Dispatch=%s names a finished or dropped owner (status owner=%d, gate owner=%d)",
			r.t.Name(), event, key, status, r.dispatch[key].status, count, gate)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
}

// checkNotice requires each ended request that Dispatch refused to be told.
// The drop or unsent path can tell the caller instead if it already ended the
// decision; unlike a refusal notice, a drop notice may precede the HTTP reply.
func (r *statusOrderRig) checkNotice(req orderRequest) {
	r.t.Helper()
	var notices int
	for _, row := range irrRowsAfter(r.t, r.ownerRig, req.row.id) {
		notice, ok := row.payload.(record.ControllerNotice)
		if !ok || row.issue != req.key || notice.Kind != "message-refused" {
			continue
		}
		if req.row.write.Call != "" && !strings.Contains(notice.Reason, req.row.write.Call) {
			continue
		}
		write := req.row.write.Status + " on " + req.key
		switch {
		case (req.dropped || req.refusal == "late-unsent") && strings.Contains(notice.Reason, "did not send another attempt to write "+write+" "):
			notices++
		case row.id <= req.toldAfter:
			continue
		case req.refusal == "for-good" && strings.Contains(notice.Reason, "The status "+req.row.write.Status+" is not set."):
			notices++
		case strings.Contains(notice.Reason, "Dispatch refused the daemon's write of "+write):
			notices++
		}
	}
	if notices == 1 {
		return
	}
	if notices > 1 {
		r.t.Errorf("%s: invariant 5: row %d (%s on %s) queued %d caller notices, want one",
			r.t.Name(), req.row.id, req.row.write.Status, req.key, notices)
		return
	}
	r.t.Errorf("%s: invariant 5: row %d (%s on %s) ended %q without a caller notice; record=%s Dispatch=%s",
		r.t.Name(), req.row.id, req.row.write.Status, req.key, req.refusal, issue(r.t, r.pool, req.key).Status, r.dispatch[req.key].status)
}

// checkFinal checks status convergence, released ownership, and exactly the expected caller notices.
func (r *statusOrderRig) checkFinal(first, second orderRequest) {
	r.t.Helper()
	r.checkOwners("final")
	for _, key := range []string{ownerRoot, ownerChild} {
		got, remote := issue(r.t, r.pool, key), r.dispatch[key]
		if got.Status != remote.status {
			r.t.Errorf("%s: invariant 1: %s record=%s/%s (owner=%d) Dispatch=%s (seq=%d)", r.t.Name(), key, got.Phase, got.Status, got.StatusOwner, remote.status, remote.seq)
		}
		if remote.parent != "" && got.HoldsGate && !r.rootRuns[key] {
			r.t.Errorf("%s: invariant 4: %s holds a gate (owner=%d) without a root start; record=%s Dispatch=%s under %s",
				r.t.Name(), key, got.GateMarkOwner, got.Status, remote.status, remote.parent)
		}
	}
	for _, req := range []orderRequest{first, second} {
		if req.rejected || req.written {
			continue
		}
		req.dropped = req.row.id != 0 && !r.queued(&req)
		r.checkNotice(req)
	}
}
