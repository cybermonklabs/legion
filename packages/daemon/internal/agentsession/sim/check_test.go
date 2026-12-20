package sim

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// observed is what a simulation saw of one session's run besides its log.
type observed struct {
	// acks is each delivery whose submit the client got an answer to, and the seq it answered.
	acks map[string]int64
	// starts is each token the fake tools' journal holds, in the order the tools started.
	starts []string
	// startedAt is what held when each call's tool_started committed, before its tool ran.
	startedAt map[string]startView
	// marked is what the executor held of each call when the driver wrote its may_have_run.
	marked map[string]markView
	// acquired is each lease taken: its epoch, and the log's head seq just after.
	acquired []acquired
	// requests is each model request, in order.
	requests []request
	// runsSent is each Run a driver sent.
	runsSent []runSent
	// loadStarted is, for each epoch, the started calls with no result the first Load after its
	// acquire showed.
	loadStarted map[int64][]string
	// reconciledAt is, for each epoch, the log's head seq when its first Reconcile answered.
	reconciledAt map[int64]int64
}

func newObserved() *observed {
	return &observed{
		acks: map[string]int64{}, startedAt: map[string]startView{}, marked: map[string]markView{},
		loadStarted: map[int64][]string{}, reconciledAt: map[int64]int64{},
	}
}

// markView is the executor's record of a call when its may_have_run was written, nil for none,
// and whether the toolwrap it names lived.
type markView struct {
	rec   *toolwrap.Record
	alive bool
}

// runSent is a Run a driver sent: its epoch and call, and whether the log held the call's
// tool_started when it was sent.
type runSent struct {
	epoch         int64
	call          string
	startedLogged bool
}

// startView is what held when a call's tool_started committed: the epoch it was written under,
// whether the log held the call's result, whether a newer epoch had written in the session, and
// whether a newer epoch had reconciled the call.
type startView struct {
	epoch                                int64
	resultBefore, newerWrite, newerRecon bool
}

type acquired struct{ epoch, head int64 }

// request is a model request: the log's head seq when it was made, and each call it shows the
// model as one that may have run.
type request struct {
	head       int64
	mayHaveRun []string
}

// violation is a property of the model that a run of the harness broke.
type violation struct {
	property, detail string
}

func (v violation) String() string { return v.property + ": " + v.detail }

// checkTrace holds a session's log and what the simulation saw of its run to the model's
// properties and to the rules the implementation must keep (tests/models/agentsession/README.md),
// and to the rules each of the model's steps keeps, so a log no run of the model could write fails
// as well:
//
//   - NoLostInput: an acknowledged input is in the log once, at the seq its client was answered.
//   - NoSecondStart: a tool started at most once, never once the log held its result, and only
//     under a tool_started of its own.
//   - OneResultPerCall: a call has at most one tool_result.
//   - FencedWrites: no driver write of an epoch commits after a newer epoch took the lease.
//   - CheckpointKeepsPairs: no checkpoint covers a planned call without its result.
//   - MayHaveRunOnlyWithoutRecord: a call is marked may-have-run only while the executor holds no
//     record of its process (a starting record whose toolwrap lives is one), and the next model
//     request shows it so.
//   - NotStartedOnlyWithoutStart: a result that says the tool did not run is for a tool that
//     never ran.
//   - NoStartAfterNewerReconcile: no tool starts after a newer epoch reconciled its call or wrote.
//   - NoStartAfterCancel: no tool_started commits after its turn's cancel_applied.
//   - OneRunPerEpoch: a driver sends Run for a call at most once per lease epoch, and never once
//     the log holds the call's tool_started.
//   - NoWriteBeforeReconcile: a driver that acquired a session with started calls and no result
//     writes nothing under that epoch until its Reconcile answered.
//   - SavedBeforeActed: a call is planned only after the model reply that asks for it is saved.
//   - CancelEndsTurn: a cancelled turn takes no model reply and ends cancelled.
func checkTrace(evs []event.Event, o *observed) []violation {
	var out []violation
	add := func(property, format string, args ...any) {
		out = append(out, violation{property, fmt.Sprintf(format, args...)})
	}

	inputs := map[string][]int64{}
	type call struct {
		turn                               int64
		token                              string
		planned, started, result, mayRunAt int64
		status                             event.ResultStatus
		results                            int
		notStarted                         bool
	}
	calls := map[string]*call{}
	callOfToken := map[string][]string{}
	replyCalls := map[int64]map[string]bool{}
	cancelledAt := map[int64]int64{}
	endedCode := map[int64]event.TurnCode{}
	var newestDriver int64
	for _, ev := range evs {
		if ev.Author != event.AuthorDriver || len(o.loadStarted[ev.Epoch]) == 0 {
			continue
		}
		if at, ok := o.reconciledAt[ev.Epoch]; !ok || ev.Seq <= at {
			add("NoWriteBeforeReconcile", "driver seq %d (%s) under epoch %d, whose Load showed started calls %v, committed before its Reconcile answered (at head %d, answered %t)",
				ev.Seq, ev.Kind, ev.Epoch, o.loadStarted[ev.Epoch], at, ok)
		}
	}
	for _, ev := range evs {
		var b struct {
			DeliveryID  string             `json:"delivery_id"`
			Turn        int64              `json:"turn"`
			CallID      string             `json:"call_id"`
			Args        json.RawMessage    `json:"args"`
			Status      event.ResultStatus `json:"status"`
			Code        event.TurnCode     `json:"code"`
			CoversToSeq int64              `json:"covers_to_seq"`
			Items       []event.Item       `json:"items"`
		}
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			add("log", "seq %d: %v", ev.Seq, err)
			continue
		}
		if ev.Author == event.AuthorDriver {
			if ev.Epoch < newestDriver {
				add("FencedWrites", "driver seq %d under epoch %d follows a driver write under epoch %d", ev.Seq, ev.Epoch, newestDriver)
			}
			newestDriver = max(newestDriver, ev.Epoch)
			for _, a := range o.acquired {
				if a.epoch > ev.Epoch && ev.Seq > a.head {
					add("FencedWrites", "driver seq %d under epoch %d committed after epoch %d took the lease at seq %d", ev.Seq, ev.Epoch, a.epoch, a.head)
				}
			}
		}
		switch ev.Kind {
		case event.KindInput:
			inputs[b.DeliveryID] = append(inputs[b.DeliveryID], ev.Seq)
		case event.KindModelReply:
			if at, ok := cancelledAt[b.Turn]; ok {
				add("CancelEndsTurn", "a model reply of turn %d at seq %d follows its cancel_applied at seq %d", b.Turn, ev.Seq, at)
			}
			if replyCalls[b.Turn] == nil {
				replyCalls[b.Turn] = map[string]bool{}
			}
			for _, it := range b.Items {
				if it.Type == event.ItemFunctionCall {
					replyCalls[b.Turn][it.CallID] = true
				}
			}
		case event.KindToolPlanned:
			var a toolArgs
			_ = json.Unmarshal(b.Args, &a)
			token := a.token("")
			calls[b.CallID] = &call{turn: b.Turn, token: token, planned: ev.Seq}
			if token != "" {
				callOfToken[token] = append(callOfToken[token], b.CallID)
			}
			if !replyCalls[b.Turn][b.CallID] {
				add("SavedBeforeActed", "call %s is planned at seq %d with no saved model reply of turn %d that asks for it", b.CallID, ev.Seq, b.Turn)
			}
			if at, ok := cancelledAt[b.Turn]; ok {
				add("CancelEndsTurn", "call %s of turn %d is planned at seq %d after its cancel_applied at seq %d", b.CallID, b.Turn, ev.Seq, at)
			}
		case event.KindToolStarted:
			if c := calls[b.CallID]; c != nil {
				c.started = ev.Seq
				if at, ok := cancelledAt[c.turn]; ok {
					add("NoStartAfterCancel", "call %s's tool_started at seq %d follows its turn %d's cancel_applied at seq %d", b.CallID, ev.Seq, c.turn, at)
				}
			}
		case event.KindToolResult:
			if c := calls[b.CallID]; c != nil {
				c.results++
				if c.result == 0 {
					c.result, c.status = ev.Seq, b.Status
				}
				if ev.Author == event.AuthorExecutor && strings.Contains(string(ev.Body), executor.NotStartedText) {
					c.notStarted = true
				}
			}
		case event.KindCancelApplied:
			if _, ok := cancelledAt[b.Turn]; !ok {
				cancelledAt[b.Turn] = ev.Seq
			}
		case event.KindTurnEnded:
			endedCode[b.Turn] = b.Code
		case event.KindCheckpoint:
			for id, c := range calls {
				if c.planned <= b.CoversToSeq && (c.result == 0 || c.result > b.CoversToSeq) {
					add("CheckpointKeepsPairs", "the checkpoint at seq %d covers to seq %d, which splits call %s (planned %d, result %d)", ev.Seq, b.CoversToSeq, id, c.planned, c.result)
				}
			}
		}
	}
	for turn, at := range cancelledAt {
		if code, ok := endedCode[turn]; ok && code != event.CodeCancelled {
			add("CancelEndsTurn", "turn %d, cancelled at seq %d, ended %s", turn, at, code)
		}
	}

	for u, seqs := range inputs {
		if len(seqs) > 1 {
			add("NoLostInput", "delivery %s is in the log %d times, at %v", u, len(seqs), seqs)
		}
	}
	for u, seq := range o.acks {
		if got := inputs[u]; len(got) != 1 || got[0] != seq {
			add("NoLostInput", "delivery %s was acknowledged with seq %d, but the log holds it at %v", u, seq, got)
		}
	}

	runs := map[string]int{}
	for _, token := range o.starts {
		runs[token]++
	}
	for token, n := range runs {
		ids := callOfToken[token]
		if n > 1 {
			add("NoSecondStart", "the tool of token %s (calls %v) started %d times", token, ids, n)
		}
		if len(ids) != 1 {
			add("NoSecondStart", "the tool of token %s ran for calls %v: one tool call planned as %d calls", token, ids, len(ids))
			continue
		}
		id := ids[0]
		view, ok := o.startedAt[id]
		switch {
		case calls[id].started == 0 || !ok:
			add("NoStartAfterNewerReconcile", "the tool of call %s ran with no committed tool_started of its own", id)
		case view.resultBefore:
			add("NoSecondStart", "call %s's tool_started committed while the log held its result", id)
		case view.newerWrite || view.newerRecon:
			add("NoStartAfterNewerReconcile", "call %s started under epoch %d after a newer epoch wrote (%t) or reconciled it (%t)", id, view.epoch, view.newerWrite, view.newerRecon)
		}
	}

	for id, c := range calls {
		if c.status != event.StatusMayHaveRun {
			continue
		}
		// The schedules never mark a call whose starting record's toolwrap lives (the executor runs
		// in this process and leaves no starting record behind a marking); the replay's comparison
		// with the model covers that case.
		if v := o.marked[id]; v.rec != nil && (v.rec.State != toolwrap.StateStarting || v.alive) {
			add("MayHaveRunOnlyWithoutRecord", "call %s was marked may-have-run while the executor's record said %s (toolwrap alive %t)", id, v.rec.State, v.alive)
		}
		if runs[c.token] > 1 {
			add("MayHaveRunOnlyWithoutRecord", "call %s, marked may-have-run, ran %d times", id, runs[c.token])
		}
		i := slices.IndexFunc(o.requests, func(r request) bool { return r.head >= c.result })
		if i >= 0 && !slices.Contains(o.requests[i].mayHaveRun, id) {
			add("MayHaveRunOnlyWithoutRecord", "the first model request after call %s's may_have_run (seq %d) does not show it as a call that may have run (it shows %v)", id, c.result, o.requests[i].mayHaveRun)
		}
	}
	for id, c := range calls {
		if c.results > 1 {
			add("OneResultPerCall", "call %s has %d tool_results", id, c.results)
		}
		if c.notStarted && runs[c.token] > 0 {
			add("NotStartedOnlyWithoutStart", "call %s's result says its tool did not run, but the journal holds %d runs of %s", id, runs[c.token], c.token)
		}
	}
	sent := map[runSent]int{}
	for _, r := range o.runsSent {
		if r.startedLogged {
			add("OneRunPerEpoch", "a Run of %s under epoch %d was sent while the log held its tool_started", r.call, r.epoch)
		}
		sent[runSent{epoch: r.epoch, call: r.call}]++
	}
	for r, n := range sent {
		if n > 1 {
			add("OneRunPerEpoch", "%d Runs of %s were sent under epoch %d", n, r.call, r.epoch)
		}
	}
	slices.SortFunc(out, func(a, b violation) int { return compareStrings(a.String(), b.String()) })
	return out
}
