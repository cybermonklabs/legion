package sim

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

type observed struct {
	acks         map[string]int64
	starts       []string
	startedAt    map[string]startView
	marked       map[string]markView
	acquired     []acquired
	requests     []request
	runsSent     []runSent
	loadStarted  map[int64][]string
	reconciledAt map[int64]int64
}

func newObserved() *observed {
	return &observed{
		acks: map[string]int64{}, startedAt: map[string]startView{}, marked: map[string]markView{},
		loadStarted: map[int64][]string{}, reconciledAt: map[int64]int64{},
	}
}

type markView struct {
	rec   *toolwrap.Record
	alive bool
}

type runSent struct {
	epoch         int64
	call          string
	startedLogged bool
}

type startView struct {
	epoch                                int64
	resultBefore, newerWrite, newerRecon bool
}

type acquired struct{ epoch, head int64 }

type request struct {
	head       int64
	mayHaveRun []string
}

type violation struct {
	property, detail string
}

func (v violation) String() string { return v.property + ": " + v.detail }

func checkTrace(evs []event.Event, o *observed) []violation {
	var out []violation
	add := func(property, format string, args ...any) {
		out = append(out, violation{property, fmt.Sprintf(format, args...)})
	}

	inputs := map[string][]int64{}
	calls := map[string]*traceCall{}
	callOfToken := map[string][]string{}
	replyCalls := map[int64]map[string]bool{}
	cancelledAt := map[int64]int64{}
	endedCode := map[int64]event.TurnCode{}
	pairs := checkpointPairs{}
	var newestDriver int64
	checkReconcileWrites(evs, o, add)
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
			pairs.reply(ev.Seq, b.Items)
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
			pairs.plan(ev.Seq, b.CallID)
			var a toolArgs
			_ = json.Unmarshal(b.Args, &a)
			token := a.token("")
			calls[b.CallID] = &traceCall{turn: b.Turn, token: token}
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
			pairs.result(ev.Seq, b.CallID)
			if c := calls[b.CallID]; c != nil {
				c.results++
				if c.result == 0 {
					c.result, c.status = ev.Seq, b.Status
				}
				if ev.Author == event.AuthorExecutor && b.Status == event.StatusNotStarted {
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
			pairs.check(ev.Seq, b.CoversToSeq, add)
		}
	}
	checkCancelledTurns(cancelledAt, endedCode, add)
	checkInputs(inputs, o.acks, add)
	checkToolOutcomes(calls, callOfToken, o, add)
	checkRunCommands(o.runsSent, add)
	slices.SortFunc(out, func(a, b violation) int { return compareStrings(a.String(), b.String()) })
	return out
}
