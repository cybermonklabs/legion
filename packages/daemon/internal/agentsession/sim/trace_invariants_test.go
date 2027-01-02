package sim

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

type traceCall struct {
	turn            int64
	token           string
	started, result int64
	status          event.ResultStatus
	results         int
	notStarted      bool
}

type violationSink func(string, string, ...any)

func checkReconcileWrites(evs []event.Event, o *observed, add violationSink) {
	for _, ev := range evs {
		if ev.Author != event.AuthorDriver || len(o.loadStarted[ev.Epoch]) == 0 {
			continue
		}
		if at, ok := o.reconciledAt[ev.Epoch]; !ok || ev.Seq <= at {
			add("NoWriteBeforeReconcile", "driver seq %d (%s) under epoch %d, whose Load showed started calls %v, committed before its Reconcile answered (at head %d, answered %t)", ev.Seq, ev.Kind, ev.Epoch, o.loadStarted[ev.Epoch], at, ok)
		}
	}
}

func checkCancelledTurns(cancelledAt map[int64]int64, endedCode map[int64]event.TurnCode, add violationSink) {
	for turn, at := range cancelledAt {
		switch code, ok := endedCode[turn]; {
		case !ok:
			add("CancelEndsTurn", "turn %d, cancelled at seq %d, has no turn_ended", turn, at)
		case code != event.CodeCancelled:
			add("CancelEndsTurn", "turn %d, cancelled at seq %d, ended %s", turn, at, code)
		}
	}
}

func checkInputs(inputs map[string][]int64, acks map[string]int64, add violationSink) {
	for u, seqs := range inputs {
		if len(seqs) > 1 {
			add("NoLostInput", "delivery %s is in the log %d times, at %v", u, len(seqs), seqs)
		}
	}
	for u, seq := range acks {
		if got := inputs[u]; len(got) != 1 || got[0] != seq {
			add("NoLostInput", "delivery %s was acknowledged with seq %d, but the log holds it at %v", u, seq, got)
		}
	}
}

func checkToolOutcomes(calls map[string]*traceCall, callOfToken map[string][]string, o *observed, add violationSink) {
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
}

func checkRunCommands(runsSent []runSent, add violationSink) {
	sent := map[runSent]int{}
	for _, r := range runsSent {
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
}
