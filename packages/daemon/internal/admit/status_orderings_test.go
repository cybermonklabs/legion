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
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	orderCall         statusOrderEvent = "call"
	orderSend         statusOrderEvent = "send"
	orderDrop         statusOrderEvent = "drop"
	orderOption       statusOrderEvent = "old-option-step"
	orderNamed        statusOrderEvent = "old-named-step"
	orderAnswer       statusOrderEvent = "answer"
	orderLater        statusOrderEvent = "later-steps"
	orderPerson       statusOrderEvent = "person-stop-return"
	orderDaemon       statusOrderEvent = "daemon-move"
	orderDaemonSend   statusOrderEvent = "daemon-send"
	orderDaemonStep   statusOrderEvent = "daemon-step"
	orderDaemonAnswer statusOrderEvent = "daemon-answer"
	orderNextPhase    statusOrderEvent = "next-phase"
	// allStatusOrders requests every legal schedule instead of a deterministic sample.
	allStatusOrders = "LEGION_ALL_STATUS_ORDERINGS"
)

type orderDaemonMove string

const (
	orderPromotion orderDaemonMove = "promotion"
	orderPhaseMove orderDaemonMove = "phase"
	orderClose     orderDaemonMove = "close"
)

type orderStage uint8

const (
	stageWaiting orderStage = iota
	stageSent
	stageOptionCommitted
	stageNamedCommitted
	stageAnswered
)

// The routes allow children options only on backlog and icebox, and parent=include
// only on todo. Two distinct statuses therefore cannot both take parent=include.
func statusOrderCases() []statusOrderCase {
	statuses := []string{"backlog", "icebox", "todo"}
	type option struct{ children, parent string }
	plain := option{}
	options := func(status string) []option {
		if status == "todo" {
			return []option{plain, {parent: intake.IncludeArgument}}
		}
		return []option{plain, {children: intake.IncludeArgument}, {children: intake.UnlinkArgument}}
	}
	var cases []statusOrderCase
	for _, from := range statuses {
		for _, to := range statuses {
			if from == to {
				continue
			}
			for _, first := range options(from) {
				for _, second := range options(to) {
					kind, key, person := "plain", ownerChild, ownerChild
					switch {
					case first.children != "" || second.children != "":
						if first.parent != "" || second.parent != "" {
							continue // Both calls name the same issue on this two-issue tree.
						}
						key = ownerRoot
						kind = "children_include"
						if first.children == intake.UnlinkArgument || second.children == intake.UnlinkArgument {
							kind = "children_unlink"
						}
					case first.parent != "" || second.parent != "":
						kind, person = "parent_include", ownerRoot
					}
					name := func(status string, opt option) string {
						switch {
						case opt.children != "":
							return status + "_" + opt.children + "_children"
						case opt.parent != "":
							return status + "_include_parent"
						default:
							return status
						}
					}
					cases = append(cases, statusOrderCase{
						name:   kind + "/" + name(from, first) + "_then_" + name(to, second),
						first:  intake.StatusCallIssue{Key: key, Status: from, Children: first.children, Parent: first.parent},
						second: intake.StatusCallIssue{Key: key, Status: to, Children: second.children, Parent: second.parent},
						person: person,
					})
				}
			}
		}
	}
	// Parent include has only one legal target. Keep the same-status pair
	// so the table also exercises a parent option on both requests.
	returnParent := intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument}
	cases = append(cases, statusOrderCase{"parent_include/todo_include_parent_then_todo_include_parent",
		returnParent, returnParent, ownerRoot})
	return cases
}

// TestStatusCallOrderings covers caller/person orderings and races of the actual
// daemon row against the caller's write. The caller/person family also backs
// TestStatusCallOrderingsAtTwoOutOfWorkStatuses and
// TestStatusCallOrderingsParentIncludeWithThePersonMovingTheChild.
func TestStatusCallOrderings(t *testing.T) {
	t.Parallel()
	all := os.Getenv(allStatusOrders) == "1"
	type selections struct{ all, sample [][]string }
	selectOrders := func(orders [][]string) selections {
		if all {
			return selections{all: orders}
		}
		return selections{orders, sampleStatusOrders(orders)}
	}
	families := [2][2]selections{
		{selectOrders(statusOrders(false)), selectOrders(statusOrders(true))},
		{selectOrders(daemonStatusOrders(false)), selectOrders(daemonStatusOrders(true))},
	}
	seenKinds := make(map[string]bool)
	for ci, tc := range statusOrderCases() {
		option := tc.first.Children != "" || tc.first.Parent != ""
		options := 0
		if option {
			options = 1
		}
		kind, _, _ := strings.Cut(tc.name, "/")
		if !seenKinds[kind] {
			seenKinds[kind] = true
			// Check the queue-to-send and send-to-answer ownership races
			// before the parallel schedules. A fail-fast run reports the
			// ownership failure even if a later schedule has another defect.
			for _, order := range daemonCountRaces(option) {
				t.Run(tc.name+"/taken/daemon-race/phase/"+strings.Join(order, "."), func(t *testing.T) {
					runStatusOrderCase(t, tc, "taken", "taken", order, orderPhaseMove)
				})
			}
		}
		for ai, answers := range []struct{ name, first, second string }{
			{"taken", "taken", "taken"},
			{"parent-rule", "parent-rule", "taken"},
			{"first-for-good", "for-good", "taken"},
			{"second-for-good", "taken", "for-good"},
		} {
			for mi, move := range []orderDaemonMove{orderPromotion, orderPhaseMove, orderClose} {
				for fi, family := range []string{"caller-person", "daemon-race"} {
					t.Run(tc.name+"/"+answers.name+"/"+family+"/"+string(move), func(t *testing.T) {
						t.Parallel()
						selected := families[fi][options]
						orders := selected.all
						if !all {
							sample := selected.sample
							orders = sample[(ci+3*ai+mi)%len(sample):][:1]
							// Retain the placement extremes for phase and close on the
							// first plain pair, in addition to one schedule per cell.
							if ci == 0 && family == "daemon-race" && (move == orderPhaseMove || move == orderClose) {
								orders = sample
							}
							if family == "caller-person" && move == orderPhaseMove &&
								(tc.name == "children_include/backlog_include_children_then_icebox_include_children" ||
									tc.name == "parent_include/todo_include_parent_then_icebox" && answers.name == "taken") {
								orders = sample
							}
						}
						t.Logf("running %d of %d orderings", len(orders), len(selected.all))
						for _, order := range orders {
							t.Run(strings.Join(order, "."), func(t *testing.T) {
								runStatusOrderCase(t, tc, answers.first, answers.second, order, move)
							})
						}
					})
				}
			}
		}
	}
}

// daemonStatusOrders inserts the daemon row's four events independently into
// each caller timeline. The caller/person family covers person-stop-return at
// every caller boundary; this family puts it after the caller's events but
// lets the daemon's events run on either side of it.
// The later write can land after the later call; ClaimRow holds it on the
// issue's lane if the earlier row still exists (record.outboxInOrder).
func daemonStatusOrders(option bool) [][]string {
	old := []statusOrderEvent{orderSend, orderNamed, orderAnswer}
	if option {
		old = []statusOrderEvent{orderSend, orderOption, orderNamed, orderAnswer}
	}
	daemon := []statusOrderEvent{orderDaemon, orderDaemonSend, orderDaemonStep, orderDaemonAnswer}
	var orders [][]string
	add := func(callers []statusOrderEvent) {
		callers = append(callers, orderPerson)
		order := make([]string, len(callers)+len(daemon))
		var merge func(i, j, n int)
		merge = func(i, j, n int) {
			if i == len(callers) && j == len(daemon) {
				orders = append(orders, slices.Clone(order))
				return
			}
			if i < len(callers) {
				order[n] = string(callers[i])
				merge(i+1, j, n+1)
			}
			if j < len(daemon) {
				order[n] = string(daemon[j])
				merge(i, j+1, n+1)
			}
		}
		merge(0, 0, 0)
	}
	// Do not remove the old send when the later call runs first: the later
	// call can be denied at admission and leave the old row live.
	for drop := 0; drop <= len(old); drop++ {
		for later := drop; later <= len(old); later++ {
			timeline := []statusOrderEvent{orderCall}
			timeline = append(timeline, old[:drop]...)
			timeline = append(timeline, orderDrop)
			timeline = append(timeline, old[drop:later]...)
			timeline = append(timeline, orderLater)
			add(append(timeline, old[later:]...))
		}
	}
	return orders
}

func daemonCountRaces(option bool) [][]string {
	race := func(x, y statusOrderEvent) []string {
		order := []string{string(orderDaemon), string(x), string(y), string(orderDaemonStep),
			string(orderDaemonAnswer), string(orderCall), string(orderSend), string(orderDrop)}
		if option {
			order = append(order, string(orderOption))
		}
		return append(order, string(orderNamed), string(orderAnswer), string(orderLater), string(orderPerson))
	}
	return [][]string{race(orderNextPhase, orderDaemonSend), race(orderDaemonSend, orderNextPhase)}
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
	// lease is the token from the real outbox claim, retained through its answer.
	lease string
	stage orderStage
	steps []orderStep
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
	// claimWrites checks real lane and claim rules in the split schedules.
	claimWrites bool
}

// runStatusOrder applies each event and checks the invariants during and after delivery.
func runStatusOrder(t *testing.T, tc statusOrderCase, answer string, order []string) {
	t.Helper()
	runStatusOrderCase(t, tc, answer, "taken", order, "")
}

const orderMergePR = 42

func seedStatusOrderRig(t *testing.T, move orderDaemonMove, person string) *statusOrderRig {
	t.Helper()
	rig := seedOwnerTree(t, func(tree map[string]*record.Issue) {
		delete(tree, ownerGrandchild)
		delete(tree, ownerSibling)
		delete(tree, ownerNephew)
		if move == orderPromotion {
			// A promotion sees todo at Dispatch before counting in_progress.
			tree[person].Status, tree[person].DispatchStatus = "todo", "todo"
		}
		if move == orderClose {
			// This leaf can close on its checks once merged. closeRootRefusal rejects
			// close_root once an issue has started a phase.
			child := tree[ownerChild]
			child.Phase = phase.Merging
			child.Status = workflow.PhaseStatus(child.Phase)
			child.DispatchStatus = child.Status
		}
	})
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	if move == orderClose {
		rig.pullRequest(ownerChild, orderMergePR, record.PullRequestOpen)
	}
	r := &statusOrderRig{ownerRig: rig, dispatch: make(map[string]orderIssue), rootRuns: map[string]bool{ownerRoot: true}}
	for _, key := range []string{ownerRoot, ownerChild} {
		got := issue(t, r.pool, key)
		r.dispatch[key] = orderIssue{status: got.DispatchStatus, parent: deref(got.Parent), seq: got.LastDispatchSeq}
	}
	if move == orderClose {
		// The merge stands the leaf in verifying (workflow's closeMerged), whose status write,
		// testing, lands before the case begins: the daemon's move the case races is the close
		// alone, queued on a passing read of its checks (mergeClose).
		r.merge(ownerChild, orderMergePR)
		r.drain()
	}
	return r
}

func runStatusOrderCase(t *testing.T, tc statusOrderCase, firstAnswer, secondAnswer string, order []string, move orderDaemonMove) {
	t.Helper()
	split := slices.Contains(order, string(orderDaemonSend))
	countRace := slices.Contains(order, string(orderNextPhase))
	r := seedStatusOrderRig(t, move, tc.person)
	r.claimWrites = split
	if !countRace {
		if tc.first.Parent != "" || tc.second.Parent != "" {
			// A parent option must have a parent to bring back.
			childStatus := "backlog"
			if tc.second.Parent != "" && tc.first.Status == childStatus {
				childStatus = "icebox"
			}
			r.person(ownerChild, childStatus)
			r.person(ownerRoot, "backlog")
		} else if move != "" && tc.first.Status == "todo" {
			r.person(tc.first.Key, "backlog")
		} else if tc.first.Children == "" && tc.second.Children != "" {
			// A plain first stop is legal while the child is already out
			// of work; a later return can race the second call's option.
			r.person(ownerChild, "backlog")
		}
	}
	r.lastRow = irrLastID(t, r.ownerRig)
	var first, second, daemon orderRequest
	var firstWanted, daemonWanted orderStage
	laterReady := false
	daemonKey := tc.person
	if countRace || move == orderClose {
		daemonKey = ownerChild // The close starts on the issue without an open child.
	}
	for _, event := range order {
		switch statusOrderEvent(event) {
		case orderCall:
			first = r.call("first", tc.first)
		case orderSend:
			firstWanted = stageSent
		case orderDrop:
			second = r.call("second", tc.second)
		case orderOption:
			firstWanted = stageOptionCommitted
		case orderNamed:
			firstWanted = stageNamedCommitted
		case orderAnswer:
			firstWanted = stageAnswered
		case orderLater:
			laterReady = true
		case orderPerson:
			r.person(tc.person, "icebox")
			r.checkPass("person-stop")
			r.person(tc.person, "todo")
		case orderDaemon:
			if move != "" {
				daemon = r.daemonMove(daemonKey, move)
			} else if key := tc.person; r.permits(key, "testing") && r.dispatch[key].status != "testing" {
				r.echo(key, "testing")
				v := r.dispatch[key]
				v.status, v.seq = "testing", v.seq+1
				r.dispatch[key] = v
			}
		case orderDaemonSend:
			daemonWanted = stageSent
		case orderDaemonStep:
			daemonWanted = stageNamedCommitted
		case orderDaemonAnswer:
			daemonWanted = stageAnswered
		case orderNextPhase:
			if daemon.row.id == 0 {
				t.Fatal("premise: the older phase did not queue a status row")
			}
			next := r.queueDaemonStatus(daemon.key, "needs_review")
			if next.row.id <= daemon.row.id {
				t.Fatal("premise: the next phase did not queue a newer status row")
			}
		}
		// ClaimRow enforces FIFO and the parent's lane dependency. A pending
		// send spends no attempt until it acquires the lane. A drop cancels the
		// pending send, but not the Dispatch steps of an already-sent request.
		for {
			progress := false
			if firstWanted != stageWaiting && r.advance(&first, firstWanted, firstAnswer) {
				firstWanted = stageWaiting
				progress = true
			}
			if laterReady && (!r.queued(&second) || (split || !r.queued(&first)) && r.deliverWithAnswer(&second, secondAnswer)) {
				laterReady = false
				progress = true
			}
			if daemonWanted != stageWaiting && r.advance(&daemon, daemonWanted, "taken") {
				daemonWanted = stageWaiting
				progress = true
			}
			if !split && daemon.row.id != 0 {
				switch head := r.statusHead(daemon.key); {
				case head == 0 || head > daemon.row.id:
					daemon = orderRequest{}
					progress = true
				case head == daemon.row.id && r.deliver(&daemon):
					daemon = orderRequest{}
					progress = true
				}
			}
			if !progress {
				break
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
		queued, err = record.NewStore().OutboxRowQueued(r.t.Context(), tx, id)
		if err != nil {
			r.t.Fatal(err)
		}
	})
	return queued
}

// statusHead keeps the caller/person family's original same-issue lane order.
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

// advance runs the requested stages once the send is no longer held.
func (r *statusOrderRig) advance(req *orderRequest, through orderStage, answer string) bool {
	if req.plan == nil {
		if !r.queued(req) {
			return true
		}
		r.send(req)
		if req.plan == nil {
			return false
		}
	}
	if req.stage < stageOptionCommitted && through >= stageOptionCommitted {
		r.optionStep(req)
	}
	if req.stage < stageNamedCommitted && through >= stageNamedCommitted {
		r.namedStep(req, answer)
	}
	if through == stageAnswered {
		r.answerCall(req, answer)
	}
	req.stage = through
	return true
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
	if !r.lease(req) {
		return
	}
	req.steps = nil
	req.changes = nil
	req.detached = nil
	req.skipped = false
	req.plan = maps.Clone(r.dispatch)
	if write.Kind == record.CloseStatusRow && write.CloseGeneration != 0 &&
		issue(r.t, r.pool, req.key).Generation != write.CloseGeneration {
		req.skipped = true
		return
	}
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
	body := fmt.Appendf(nil, `{"status":%q,"expected_sequence":%d,"include_children":%t,"include_parent":%t,"unlink_children":%t}`,
		write.Status, expected, write.IncludeChildren, write.IncludeParent, write.UnlinkChildren)
	attempt := record.OutboxAttempt{Number: req.attempt + 1, Body: body}
	row := record.OutboxRow{ID: req.row.id, Issue: req.key, LeaseToken: req.lease}
	allowed, err := intake.StatusSendAllowed(r.t.Context(), r.pool, record.NewStore(), row, write, remote, &attempt)
	if err != nil {
		r.t.Fatal(err)
	}
	if !allowed {
		req.skipped = true
		return
	}
	// StatusSendAllowed promises that a tracked daemon row still owns its
	// count when it sends. g6a1 removes that check from the guard.
	if write.TracksCount && !write.CallFenced() {
		got := issue(r.t, r.pool, req.key)
		if got.StatusOwner != row.ID {
			r.t.Errorf("invariant 2 at daemon-send: phase row %d sent a status it no longer owns on %s (owner %d)", row.ID, req.key, got.StatusOwner)
		}
	}
	req.attempt = attempt.Number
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

// lease uses the same claim as outbox.runRow, including the order of an issue's
// status rows and a child's wait for its parent (record.outboxInOrder).
func (r *statusOrderRig) lease(req *orderRequest) bool {
	r.t.Helper()
	if req.lease != "" {
		return true
	}
	if !r.claimWrites {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if _, err := tx.Exec(r.t.Context(), `update outbox set lease_token = 'test-send',
				lease_until = now() + interval '1 hour' where id = $1`, req.row.id); err != nil {
				r.t.Fatal(err)
			}
		})
		req.lease = "test-send"
		return true
	}
	// close-wait.md's publish runs on the board lane and writes no status, and a status write
	// waits behind an older one of its issue (record's outboxInOrder), so the rig runs it first,
	// as its executor would.
	if _, err := r.pool.Exec(r.t.Context(), `delete from outbox where issue = $1 and kind = $2 and id < $3`,
		req.key, string(record.OutboxKindCloseWaitPublish), req.row.id); err != nil {
		r.t.Fatalf("run the close-wait.md publish of %s: %v", req.key, err)
	}
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		row, claimed, err := record.NewStore().ClaimRow(r.t.Context(), tx, req.row.id, time.Now(), time.Hour)
		if err != nil {
			r.t.Fatal(err)
		}
		if claimed {
			req.lease = row.LeaseToken
		}
	})
	return req.lease != ""
}

func (r *statusOrderRig) optionStep(req *orderRequest) {
	if len(req.steps) > 1 {
		r.step(req, req.steps[0])
		r.checkPass("option-step:" + req.steps[0].key)
	}
}

// changeStatus and writeStatus retry a changed sequence, but callFence refuses
// a retry after a person's move and statusSendAllowed refuses a dropped row.
func (r *statusOrderRig) answerCall(req *orderRequest, answer string) {
	r.t.Helper()
	if req.refusal == "changed" && r.queued(req) &&
		(req.row.write.Call == "" || r.dispatch[req.key].humanSeq <= req.row.write.ObservedSeq) {
		req.refusal = ""
		r.send(req)
		r.optionStep(req)
		r.namedStep(req, answer)
	}
	before := record.Issue{}
	if r.claimWrites && req.refusal == "" && req.row.write.TracksCount && req.row.write.Call == "" && req.plan != nil {
		before = issue(r.t, r.pool, req.key)
	}
	r.answer(req)
	if before.StatusOwner > req.row.id {
		after := issue(r.t, r.pool, req.key)
		if after.Status != before.Status || after.StatusOwner != before.StatusOwner {
			r.t.Errorf("invariant 2 at daemon-answer: phase row %d took back %s owned by newer row %d on %s (now %s owned by %d)",
				req.row.id, before.Status, before.StatusOwner, req.key, after.Status, after.StatusOwner)
		}
	}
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
	if req.plan != nil && r.queued(req) {
		if !r.claimWrites {
			r.finish(req.key, req.row.id)
			return
		}
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if err := record.NewStore().FinishLeasedOutbox(r.t.Context(), tx, req.row.id, req.lease); err != nil {
				r.t.Fatal(err)
			}
		})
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
	if req.refusal != "" && req.row.write.Call != "" {
		req.toldAfter = irrLastID(r.t, r.ownerRig)
	}
	row, w := req.row.id, req.row.write
	if !req.dropped && req.attempt > 0 {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutOutboxAttempt(r.t.Context(), tx, row, req.lease, record.OutboxAttempt{Number: req.attempt}); err != nil {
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
	row := record.OutboxRow{ID: req.row.id, Issue: req.key, LeaseToken: req.lease}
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
		return r.mergeClose(key)
	}
	return r.queueDaemonStatus(key, status)
}

// mergeClose lets the real handlers queue the close of an issue the seed's merge stood in
// verifying (seedStatusOrderRig): a passing read of its checks, its production check recorded
// (readPasses), queues the counted close (workflow's closeOnChecks), for an issue without an
// unfinished child.
func (r *statusOrderRig) mergeClose(key string) orderRequest {
	r.t.Helper()
	before := irrLastID(r.t, r.ownerRig)
	r.readPasses(key, orderMergePR)
	for _, row := range ansStatusRows(r.t, r.ownerRig, key) {
		if row.id > before && row.write.Kind == record.CloseStatusRow {
			r.checkPass("daemon-queued:done")
			return orderRequest{key: key, row: row}
		}
	}
	return orderRequest{}
}

// queueDaemonStatus writes the count and owner of workflow.queueStatusCount.
func (r *statusOrderRig) queueDaemonStatus(key, status string) orderRequest {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	if got.Status == status {
		return orderRequest{}
	}
	before := irrLastID(r.t, r.ownerRig)
	ctx := r.t.Context()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		records := record.NewStore()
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
		r.checkPass("daemon-queued:" + status)
		return orderRequest{key: key, row: row}
	}
	r.t.Fatalf("daemon queued no %s row on %s", status, key)
	return orderRequest{}
}

// An answer settles only a count its row still owns, even for two daemon
// phase moves. The lease of the first row does not block a new phase count.
func TestC11AnEarlierDaemonRowsAnswerTakesBackNoCountOfALaterDaemonRow(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.claimWrites = true
	first := r.daemonMove(ownerChild, orderPhaseMove)
	r.send(&first)
	if first.attempt != 1 || len(first.steps) != 1 {
		t.Fatalf("premise: the older phase did not send its testing step: %+v", first)
	}
	second := r.queueDaemonStatus(ownerChild, "needs_review")
	if counted := issue(t, r.pool, ownerChild); second.row.id <= first.row.id ||
		counted.StatusOwner != second.row.id || counted.Status != "needs_review" {
		t.Fatalf("premise: the child stands at %s owned by %d, want needs_review owned by newer row %d",
			counted.Status, counted.StatusOwner, second.row.id)
	}
	r.step(&first, first.steps[0])
	if first.refusal != "" {
		t.Fatalf("premise: Dispatch refused the testing step: %s", first.refusal)
	}
	r.answer(&first)
	if after := issue(t, r.pool, ownerChild); after.StatusOwner != second.row.id || after.Status != "needs_review" {
		t.Fatalf("after the answer of row %d the child stands at %s owned by %d (Dispatch %s); want needs_review owned by newer row %d",
			first.row.id, after.Status, after.StatusOwner, after.DispatchStatus, second.row.id)
	}
}

// An older include can still land after its row was dropped. A close queued
// on the child since the drop counts nothing: it cannot hide the child's stop
// from the record or make the parent stop turn the child into a root.
func TestAnUncountedCloseDoesNotHideAnInFlightIncludeStop(t *testing.T) {
	t.Parallel()
	r := seedStatusOrderRig(t, orderClose, ownerChild)
	r.claimWrites = true
	r.lastRow = irrLastID(t, r.ownerRig)
	first := r.call("first", intake.StatusCallIssue{Key: ownerRoot, Status: "icebox", Children: intake.IncludeArgument})
	r.send(&first)
	if first.attempt != 1 || len(first.steps) != 2 {
		t.Fatalf("premise: the include request did not send its child and root steps: %+v", first)
	}
	second := r.call("second", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog"})
	if r.queued(&first) || !r.deliver(&second) || second.refusal != "parent-rule" {
		t.Fatalf("premise: the later stop must drop the earlier row and be refused by the parent rule: %+v", second)
	}
	merge := r.daemonMove(ownerChild, orderClose)
	if !r.queued(&merge) || merge.row.write.TracksCount {
		t.Fatalf("premise: the child's merge must queue a close without a count: %+v", merge)
	}
	r.optionStep(&first)
	if got := issue(t, r.pool, ownerChild); got.Status != "icebox" || got.DispatchStatus != "icebox" || got.StatusOwner != 0 {
		t.Errorf("the child's include echo left record=%s Dispatch=%s owner=%d; want icebox on both with no owner",
			got.Status, got.DispatchStatus, got.StatusOwner)
	}
	r.namedStep(&first, "taken")
	r.answer(&first)
	child, root := issue(t, r.pool, ownerChild), issue(t, r.pool, ownerRoot)
	if root.Status != "icebox" || child.HoldsGate {
		t.Errorf("after the parent's echo: parent=%s, child holds a gate=%t; want icebox and no child gate", root.Status, child.HoldsGate)
	}
}

func TestARefusedSecondStopResumesTheTaskTheFirstStopStopped(t *testing.T) {
	t.Parallel()
	t.Run("issue stop", func(t *testing.T) {
		t.Parallel()
		r := reopenedStatusOrderChild(t)
		first := r.call("first", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
		r.send(&first)
		if first.attempt != 1 {
			t.Fatalf("premise: the child's backlog was not sent: %+v", first)
		}
		second := r.call("second", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
		if r.queued(&first) || !r.deliverWithAnswer(&second, "for-good") || second.refusal != "for-good" {
			t.Fatalf("premise: the later icebox must drop the backlog row and be refused for good: %+v", second)
		}
		// Dispatch still shows the person's todo. Refusing icebox returns
		// the task to the step its earlier backlog stopped.
		if task := statusOrderChildTask(t, r); task.State != record.TaskRunning {
			t.Fatalf("the refused second stop left task %s %s (%s); want running", task.Task, task.State, task.StoppedReason)
		}
		r.namedStep(&first, "taken")
		r.answer(&first)
		r.drain()
		if got := issue(t, r.pool, ownerChild); got.Status != "backlog" || got.StatusOwner != 0 {
			t.Fatalf("the in-flight backlog landed: record=%s owner=%d; want backlog with no owner", got.Status, got.StatusOwner)
		}
	})
	t.Run("owner stop", func(t *testing.T) {
		t.Parallel()
		r := reopenedStatusOrderChild(t)
		r.drain() // Let Dispatch show in_progress before the owner's stop.
		got := issue(t, r.pool, ownerChild)
		fact := intake.TaskStopped{Issue: got.Key, Task: "default", By: ownersArchitect(t, ownerRoot), Generation: got.Generation}
		if result, err := intake.ApplyFact(t.Context(), r.pool, "api", "owner-stop", fact, r.engine, r.admission); err != nil || result.Refusal != nil {
			t.Fatalf("premise: the owner must stop the task: %+v, %v", result.Refusal, err)
		}
		if task := statusOrderChildTask(t, r); task.State != record.TaskStopped {
			t.Fatalf("premise: the owner left the task %s, want stopped", task.State)
		}
		r.person(ownerChild, "backlog")
		r.person(ownerChild, "icebox")
		// An explicit todo is allowed to release an owner's hold. A return
		// at in_progress must leave the separately stopped task alone.
		r.person(ownerChild, "in_progress")
		if task := statusOrderChildTask(t, r); task.State != record.TaskStopped {
			t.Fatalf("the issue's return left the owner-stopped task %s, want stopped", task.State)
		}
	})
}

func reopenedStatusOrderChild(t *testing.T) *statusOrderRig {
	t.Helper()
	r := seedStatusOrderRig(t, orderClose, ownerChild)
	r.claimWrites = true
	r.lastRow = irrLastID(t, r.ownerRig)
	merge := r.daemonMove(ownerChild, orderClose)
	if !r.deliver(&merge) || r.dispatch[ownerChild].status != record.DoneStatus {
		t.Fatal("premise: the child's merge did not close it")
	}
	r.person(ownerChild, "icebox")
	r.person(ownerChild, "todo")
	if got := issue(t, r.pool, ownerChild); got.Generation != 2 || got.Phase != phase.Planning {
		t.Fatalf("premise: the child reopened at generation %d in %s; want generation 2 in planning", got.Generation, got.Phase)
	}
	return r
}

func statusOrderChildTask(t *testing.T, r *statusOrderRig) record.PlanTask {
	t.Helper()
	got := issue(t, r.pool, ownerChild)
	stored := storedPlanAt(t, r.pool, got.Key, got.Generation)
	if stored == nil || len(stored.Tasks) != 1 {
		t.Fatalf("read the child's default task: plan=%+v", stored)
	}
	return stored.Tasks[0]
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
	return r.deliverWithAnswer(req, "taken")
}

func (r *statusOrderRig) deliverWithAnswer(req *orderRequest, answer string) bool {
	r.t.Helper()
	r.send(req)
	if req.plan == nil {
		return false
	}
	r.optionStep(req)
	r.namedStep(req, answer)
	r.answerCall(req, answer)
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
// before Dispatch shows it detached. Invariant 3 is about a member in work
// (R24: no issue is in work under a parent out of work). The look of a
// production check is not such a start: workflow.Engine.leaveWith opens the
// check of a merged issue at its own done (openCheckIfMerged, openCheck,
// startLook), whatever the issues above it stand at, as R20 retires a closed
// issue's claims "after any production check the issue owes", and R24 lets a
// done child stand under a parent that is not started.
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
		if start.CheckLook != 0 && !record.InLegionsWork(member) {
			continue
		}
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
// It also returns the total number of refusal notices for the issue after the row.
func (r *statusOrderRig) checkNotice(req orderRequest) (total int) {
	r.t.Helper()
	var notices int
	for _, row := range irrRowsAfter(r.t, r.ownerRig, req.row.id) {
		notice, ok := row.payload.(record.ControllerNotice)
		if !ok || row.issue != req.key || notice.Kind != "message-refused" {
			continue
		}
		total++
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
		return total
	}
	if notices > 1 {
		r.t.Errorf("%s: invariant 5: row %d (%s on %s) queued %d caller notices, want one",
			r.t.Name(), req.row.id, req.row.write.Status, req.key, notices)
		return total
	}
	r.t.Errorf("%s: invariant 5: row %d (%s on %s) ended %q without a caller notice; record=%s Dispatch=%s",
		r.t.Name(), req.row.id, req.row.write.Status, req.key, req.refusal, issue(r.t, r.pool, req.key).Status, r.dispatch[req.key].status)
	return total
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
