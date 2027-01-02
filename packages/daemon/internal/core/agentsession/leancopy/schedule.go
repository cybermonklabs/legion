package leancopy

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

var newSession = string(agentsession.EncodeState(agentsession.State{}))

func FormatSchedule(start agentsession.State, events []agentsession.Event) string {
	var b strings.Builder
	if state := agentsession.EncodeState(start); string(state) != newSession {
		b.WriteString("start " + hex.EncodeToString(state) + "\n")
	}
	for _, e := range events {
		b.WriteString(FormatEvent(e))
		b.WriteByte('\n')
	}
	return b.String()
}

func FormatEvent(e agentsession.Event) string {
	q := strconv.Quote
	switch e := e.(type) {
	case agentsession.Opened:
		return "opened " + q(e.Parent)
	case agentsession.Input:
		flag := "quiet"
		if e.Wake {
			flag = "wake"
		}
		return fmt.Sprintf("input %d %s", e.Seq, flag)
	case agentsession.TurnStarted:
		return fmt.Sprintf("turn_started %d %d", e.Seq, e.Turn)
	case agentsession.Reply:
		final := "more"
		if e.Final {
			final = "final"
		}
		line := fmt.Sprintf("reply %d %d %d %d %s %s", e.Seq, e.Turn, e.Step, e.RequestSeq, final, e.Fault)
		for _, c := range e.Calls {
			line += " " + q(string(c.ID)) + " " + c.Placement.String()
		}
		return line
	case agentsession.ToolPlanned:
		line := fmt.Sprintf("tool_planned %d %s", e.Seq, q(string(e.Call)))
		if e.EndsTurn {
			line += " ends_turn"
		}
		return line
	case agentsession.ToolStarted:
		return fmt.Sprintf("tool_started %d %s %s %s", e.Seq, q(string(e.Call)), q(e.Incarnation.Executor), q(e.Incarnation.ID))
	case agentsession.ToolResult:
		return fmt.Sprintf("tool_result %d %s %s", e.Seq, q(string(e.Call)), e.Status)
	case agentsession.CancelRequested:
		return fmt.Sprintf("cancel_requested %d", e.Seq)
	case agentsession.LimitReached:
		return fmt.Sprintf("limit_reached %d", e.Turn)
	case agentsession.CancelApplied:
		return fmt.Sprintf("cancel_applied %d %d %s", e.Seq, e.Turn, e.Code)
	case agentsession.TurnEnded:
		return fmt.Sprintf("turn_ended %d %d %s", e.Seq, e.Turn, e.Code)
	case agentsession.Checkpoint:
		return fmt.Sprintf("checkpoint %d %d", e.Seq, e.CoversTo)
	case agentsession.StopRequested:
		line := fmt.Sprintf("stop_requested %d", e.Seq)
		for _, o := range e.Origins {
			line += " " + q(o)
		}
		return line
	case agentsession.ChildrenStopping:
		line := fmt.Sprintf("children_stopping %d %d", e.Seq, e.Request)
		for _, c := range e.Children {
			line += fmt.Sprintf(" %s %d", q(c.Child), c.Request)
		}
		return line
	case agentsession.ChildStopped:
		return fmt.Sprintf("child_stopped %d %s %d", e.Seq, q(e.Child), e.Request)
	case agentsession.StopComplete:
		return fmt.Sprintf("stop_complete %d %d", e.Seq, e.Request)
	case agentsession.HoldSet:
		line := fmt.Sprintf("hold_set %d", e.Seq)
		for _, o := range e.Origins {
			line += " " + q(o)
		}
		return line
	case agentsession.HoldReleased:
		return fmt.Sprintf("hold_released %d %s", e.Seq, q(e.Origin))
	case agentsession.ProcessesEnded:
		return fmt.Sprintf("processes_ended %d %s %s %d %d %d", e.Seq, q(e.Incarnation.Executor), q(e.Incarnation.ID), e.Generation, e.Cutoff, e.Scope)
	case agentsession.ProcessesLost:
		return fmt.Sprintf("processes_lost %d %s %s", e.Seq, q(e.Incarnation.Executor), q(e.Incarnation.ID))
	case agentsession.CallsFenced:
		return fmt.Sprintf("calls_fenced %d %s %s", e.Seq, q(e.Incarnation.Executor), q(e.Incarnation.ID))
	case agentsession.EvidenceAsked:
		line := fmt.Sprintf("evidence_asked %d %d", e.Seq, e.Request)
		for _, i := range e.Unresolved {
			line += " " + q(i.Executor) + " " + q(i.ID)
		}
		return line
	case agentsession.CompleteRefused:
		return fmt.Sprintf("complete_refused %d", e.Request)
	case agentsession.RetryStops:
		return "retry_stops"
	case agentsession.LaunchReserved:
		return fmt.Sprintf("launch_reserved %d %s %s", e.Seq, q(e.Incarnation.Executor), q(e.Incarnation.ID))
	case agentsession.LeaseLost:
		return "lease_lost"
	case agentsession.Recovered:
		line := "recovered live"
		for _, list := range []struct {
			word string
			ids  []agentsession.CallID
		}{{"", e.Live}, {" exited", e.Exited}, {" missing", e.Missing}} {
			line += list.word
			for _, id := range list.ids {
				line += " " + q(string(id))
			}
		}
		return line
	case agentsession.ContextFull:
		return "context_full " + q(e.Method)
	case agentsession.CompactFailed:
		line := "compact_failed"
		if e.HistoryRefused {
			line += " history_refused"
		}
		if e.Stopping {
			line += " stopping"
		}
		if e.Interrupted {
			line += " interrupted"
		}
		return line
	}
	panic(fmt.Sprintf("leancopy: no schedule line for the event %T", e))
}

func ParseSchedule(text string) (agentsession.State, []agentsession.Event, error) {
	var (
		start  agentsession.State
		events []agentsession.Event
		first  = true
	)
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if state, ok := strings.CutPrefix(line, "start "); ok && first {
			b, err := hex.DecodeString(strings.TrimSpace(state))
			if err == nil {
				start, err = agentsession.Init(agentsession.StateVersion, b)
			}
			if err != nil {
				return start, nil, fmt.Errorf("line %d: the start state: %w", n+1, err)
			}
			first = false
			continue
		}
		first = false
		e, err := ParseEvent(line)
		if err != nil {
			return start, nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		events = append(events, e)
	}
	return start, events, nil
}

func ParseEvent(line string) (agentsession.Event, error) {
	toks, err := tokens(line)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks[1:]}
	var e agentsession.Event
	switch toks[0].text {
	case "opened":
		e = agentsession.Opened{Parent: p.str()}
	case "input":
		e = agentsession.Input{Seq: p.int(), Wake: p.flag("wake", "quiet")}
	case "turn_started":
		e = agentsession.TurnStarted{Seq: p.int(), Turn: p.int()}
	case "reply":
		r := agentsession.Reply{Seq: p.int(), Turn: p.int(), Step: p.int(), RequestSeq: p.int(), Final: p.flag("final", "more"),
			Fault: agentsession.Fault(p.enum(faultWordsOf()))}
		for p.err == nil && p.more() {
			r.Calls = append(r.Calls, agentsession.ToolCall{ID: agentsession.CallID(p.str()),
				Placement: agentsession.Placement(p.enum(placementWordsOf()))})
		}
		e = r
	case "tool_planned":
		tp := agentsession.ToolPlanned{Seq: p.int(), Call: agentsession.CallID(p.str())}
		if p.more() {
			p.word("ends_turn")
			tp.EndsTurn = true
		}
		e = tp
	case "tool_started":
		started := agentsession.ToolStarted{Seq: p.int(), Call: agentsession.CallID(p.str())}
		if p.more() {
			started.Incarnation = agentsession.Incarnation{Executor: p.str(), ID: p.str()}
		}
		e = started
	case "tool_result":
		e = agentsession.ToolResult{Seq: p.int(), Call: agentsession.CallID(p.str()),
			Status: agentsession.ResultStatus(p.enum(resultWordsOf()))}
	case "cancel_requested":
		e = agentsession.CancelRequested{Seq: p.int()}
	case "limit_reached":
		e = agentsession.LimitReached{Turn: p.int()}
	case "cancel_applied":
		e = agentsession.CancelApplied{Seq: p.int(), Turn: p.int(), Code: agentsession.TurnCode(p.enum(codeWordsOf()))}
	case "turn_ended":
		e = agentsession.TurnEnded{Seq: p.int(), Turn: p.int(), Code: agentsession.TurnCode(p.enum(codeWordsOf()))}
	case "checkpoint":
		e = agentsession.Checkpoint{Seq: p.int(), CoversTo: p.int()}
	case "stop_requested":
		v := agentsession.StopRequested{Seq: p.int()}
		for p.err == nil && p.more() {
			v.Origins = append(v.Origins, p.str())
		}
		e = v
	case "children_stopping":
		v := agentsession.ChildrenStopping{Seq: p.int(), Request: p.int()}
		for p.err == nil && p.more() {
			v.Children = append(v.Children, agentsession.ChildAsk{Child: p.str(), Request: p.int()})
		}
		e = v
	case "child_stopped":
		e = agentsession.ChildStopped{Seq: p.int(), Child: p.str(), Request: p.int()}
	case "stop_complete":
		e = agentsession.StopComplete{Seq: p.int(), Request: p.int()}
	case "hold_set":
		v := agentsession.HoldSet{Seq: p.int()}
		for p.err == nil && p.more() {
			v.Origins = append(v.Origins, p.str())
		}
		e = v
	case "hold_released":
		e = agentsession.HoldReleased{Seq: p.int(), Origin: p.str()}
	case "processes_ended":
		e = agentsession.ProcessesEnded{Seq: p.int(), Incarnation: agentsession.Incarnation{Executor: p.str(), ID: p.str()}, Generation: p.int(), Cutoff: p.int(), Scope: agentsession.EvidenceScope(p.int())}
	case "processes_lost":
		e = agentsession.ProcessesLost{Seq: p.int(), Incarnation: agentsession.Incarnation{Executor: p.str(), ID: p.str()}}
	case "calls_fenced":
		e = agentsession.CallsFenced{Seq: p.int(), Incarnation: agentsession.Incarnation{Executor: p.str(), ID: p.str()}}
	case "evidence_asked":
		v := agentsession.EvidenceAsked{Seq: p.int(), Request: p.int()}
		for p.err == nil && p.more() {
			v.Unresolved = append(v.Unresolved, agentsession.Incarnation{Executor: p.str(), ID: p.str()})
		}
		e = v
	case "complete_refused":
		e = agentsession.CompleteRefused{Request: p.int()}
	case "retry_stops":
		e = agentsession.RetryStops{}
	case "launch_reserved":
		e = agentsession.LaunchReserved{Seq: p.int(), Incarnation: agentsession.Incarnation{Executor: p.str(), ID: p.str()}}
	case "lease_lost":
		e = agentsession.LeaseLost{}
	case "recovered":
		var r agentsession.Recovered
		p.word("live")
		r.Live = p.ids("exited")
		p.word("exited")
		r.Exited = p.ids("missing")
		p.word("missing")
		r.Missing = p.ids("")
		e = r
	case "context_full":
		e = agentsession.ContextFull{Method: p.str()}
	case "compact_failed":
		var cf agentsession.CompactFailed
		if p.more() && p.toks[0].text == "history_refused" {
			p.word("history_refused")
			cf.HistoryRefused = true
		}
		if p.more() && p.toks[0].text == "stopping" {
			p.word("stopping")
			cf.Stopping = true
		}
		if p.more() && p.toks[0].text == "interrupted" {
			p.word("interrupted")
			cf.Interrupted = true
		}
		e = cf
	default:
		return nil, fmt.Errorf("no event is named %q", toks[0].text)
	}
	if p.err == nil && p.more() {
		p.err = fmt.Errorf("%d fields remain after the event", len(p.toks))
	}
	if p.err != nil {
		return nil, fmt.Errorf("%s: %w", toks[0].text, p.err)
	}
	return e, nil
}

func wordsOf[T fmt.Stringer](n int, of func(int) T) []string {
	words := make([]string, n)
	for i := range words {
		words[i] = of(i).String()
	}
	return words
}

func placementWordsOf() []string {
	return wordsOf(int(agentsession.PlaceDriver)+1, func(i int) agentsession.Placement { return agentsession.Placement(i) })
}

func resultWordsOf() []string {
	return wordsOf(int(agentsession.ResultNotStarted)+1, func(i int) agentsession.ResultStatus { return agentsession.ResultStatus(i) })
}

func codeWordsOf() []string {
	return wordsOf(int(agentsession.CodeHistoryRefused)+1, func(i int) agentsession.TurnCode { return agentsession.TurnCode(i) })
}

func faultWordsOf() []string {
	return wordsOf(int(agentsession.FaultHistoryRefused)+1, func(i int) agentsession.Fault { return agentsession.Fault(i) })
}

type token struct {
	text   string
	quoted bool
}

func tokens(line string) ([]token, error) {
	var toks []token
	for line = strings.TrimLeft(line, " \t"); line != ""; line = strings.TrimLeft(line, " \t") {
		if line[0] == '"' {
			prefix, err := strconv.QuotedPrefix(line)
			if err != nil {
				return nil, fmt.Errorf("a quoted field does not end: %w", err)
			}
			text, _ := strconv.Unquote(prefix)
			toks = append(toks, token{text: text, quoted: true})
			line = line[len(prefix):]
			continue
		}
		end := strings.IndexAny(line, " \t")
		if end < 0 {
			end = len(line)
		}
		toks = append(toks, token{text: line[:end]})
		line = line[end:]
	}
	if len(toks) == 0 {
		return nil, fmt.Errorf("the line holds no event")
	}
	return toks, nil
}

type parser struct {
	toks []token
	err  error
}

func (p *parser) more() bool { return len(p.toks) > 0 }

func (p *parser) next(what string) (token, bool) {
	if p.err != nil {
		return token{}, false
	}
	if len(p.toks) == 0 {
		p.err = fmt.Errorf("the line ends before its %s", what)
		return token{}, false
	}
	t := p.toks[0]
	p.toks = p.toks[1:]
	return t, true
}

func (p *parser) int() int64 {
	t, ok := p.next("number")
	if !ok {
		return 0
	}
	v, err := strconv.ParseInt(t.text, 10, 64)
	if err != nil || t.quoted {
		p.err = fmt.Errorf("%q is no decimal int64", t.text)
	}
	return v
}

func (p *parser) str() string {
	t, ok := p.next("quoted string")
	if ok && !t.quoted {
		p.err = fmt.Errorf("%q is not Go-quoted", t.text)
	}
	return t.text
}

func (p *parser) flag(yes, no string) bool {
	t, ok := p.next(yes + " or " + no)
	if ok && t.text != yes && t.text != no {
		p.err = fmt.Errorf("%q is neither %s nor %s", t.text, yes, no)
	}
	return t.text == yes
}

func (p *parser) enum(words []string) uint8 {
	t, ok := p.next("word")
	if !ok {
		return 0
	}
	for i, w := range words {
		if w != "unknown" && !t.quoted && t.text == w {
			return uint8(i)
		}
	}
	p.err = fmt.Errorf("%q is none of %s", t.text, strings.Join(words, ", "))
	return 0
}

func (p *parser) word(w string) {
	if t, ok := p.next(w); ok && (t.quoted || t.text != w) {
		p.err = fmt.Errorf("%q stands where %s does", t.text, w)
	}
}

func (p *parser) ids(stop string) []agentsession.CallID {
	var ids []agentsession.CallID
	for p.err == nil && p.more() && (p.toks[0].quoted || p.toks[0].text != stop) {
		ids = append(ids, agentsession.CallID(p.str()))
	}
	return ids
}
