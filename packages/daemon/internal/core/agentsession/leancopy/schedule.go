package leancopy

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// A saved schedule is a run of core events, one per line, as a simulation's driver fed them to
// agentsession.Step from a start state. A first line "start <hex>" names the start state as the
// hex of agentsession.EncodeState (a checkpoint's core_state); without it the start is a new
// session. Each other line is an event's name, then its fields in the order of its Go struct; a
// string is Go-quoted, a seq or turn is decimal, and an enum is the log's word for it. A Reply's
// calls follow its fault as pairs of an id and a placement; Recovered's lists follow the words
// live, exited and missing; a tool_planned whose call ends the turn ends with the word ends_turn.
// Blank lines and lines that start with # are skipped.
//
//	opened ""
//	opened "" one_turn
//	input 1 wake
//	turn_started 2 1
//	reply 3 1 1 more none "a" executor "b" driver
//	tool_planned 4 "a" ends_turn
//	tool_started 5 "a"
//	tool_result 6 "a" ok
//	cancel_requested 7
//	close_requested 13
//	limit_reached 2
//	cancel_applied 8 1 cancelled
//	turn_ended 9 1 cancelled
//	checkpoint 10 9
//	rewind_requested 11 3
//	rewound 14 11 13 cleared 6 9 reappended 15
//	session_ended 11 done
//	child_end_published 12
//	lease_lost
//	recovered live "a" exited missing "b"
//	context_full "shake"
//	compact_failed

// newSession is the core_state of a new session, which a schedule names by no start line.
var newSession = string(agentsession.EncodeState(agentsession.State{}))

// FormatSchedule writes a start state and the events after it as a saved schedule.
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

// FormatEvent writes one line of a saved schedule.
func FormatEvent(e agentsession.Event) string {
	q := strconv.Quote
	switch e := e.(type) {
	case agentsession.Opened:
		line := "opened " + q(e.Parent)
		if e.OneTurn {
			line += " one_turn"
		}
		return line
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
		line := fmt.Sprintf("reply %d %d %d %s %s", e.Seq, e.Turn, e.Step, final, e.Fault)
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
		return fmt.Sprintf("tool_started %d %s", e.Seq, q(string(e.Call)))
	case agentsession.ToolResult:
		return fmt.Sprintf("tool_result %d %s %s", e.Seq, q(string(e.Call)), e.Status)
	case agentsession.CancelRequested:
		return fmt.Sprintf("cancel_requested %d", e.Seq)
	case agentsession.CloseRequested:
		return fmt.Sprintf("close_requested %d", e.Seq)
	case agentsession.LimitReached:
		return fmt.Sprintf("limit_reached %d", e.Turn)
	case agentsession.CancelApplied:
		return fmt.Sprintf("cancel_applied %d %d %s", e.Seq, e.Turn, e.Code)
	case agentsession.TurnEnded:
		return fmt.Sprintf("turn_ended %d %d %s", e.Seq, e.Turn, e.Code)
	case agentsession.Checkpoint:
		return fmt.Sprintf("checkpoint %d %d", e.Seq, e.CoversTo)
	case agentsession.RewindRequested:
		return fmt.Sprintf("rewind_requested %d %d", e.Seq, e.To)
	case agentsession.Rewound:
		var b strings.Builder
		fmt.Fprintf(&b, "rewound %d %d %d cleared", e.Seq, e.Request, e.CoversTo)
		for _, seq := range e.Cleared {
			fmt.Fprintf(&b, " %d", seq)
		}
		b.WriteString(" reappended")
		for _, seq := range e.Reappended {
			fmt.Fprintf(&b, " %d", seq)
		}
		return b.String()
	case agentsession.SessionEnded:
		return fmt.Sprintf("session_ended %d %s", e.Seq, e.Code)
	case agentsession.ChildEndPublished:
		return fmt.Sprintf("child_end_published %d", e.Seq)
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
		return "compact_failed"
	}
	panic(fmt.Sprintf("leancopy: no schedule line for the event %T", e))
}

// ParseSchedule reads a saved schedule: its start state and its events.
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
				start, err = agentsession.Init(b)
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

// ParseEvent reads one line of a saved schedule.
func ParseEvent(line string) (agentsession.Event, error) {
	toks, err := tokens(line)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks[1:]}
	var e agentsession.Event
	switch toks[0].text {
	case "opened":
		o := agentsession.Opened{Parent: p.str()}
		if p.more() {
			p.word("one_turn")
			o.OneTurn = true
		}
		e = o
	case "input":
		e = agentsession.Input{Seq: p.int(), Wake: p.flag("wake", "quiet")}
	case "turn_started":
		e = agentsession.TurnStarted{Seq: p.int(), Turn: p.int()}
	case "reply":
		r := agentsession.Reply{Seq: p.int(), Turn: p.int(), Step: p.int(), Final: p.flag("final", "more"),
			Fault: agentsession.Fault(p.enum(faultWordsOf()))}
		for p.more() {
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
		e = agentsession.ToolStarted{Seq: p.int(), Call: agentsession.CallID(p.str())}
	case "tool_result":
		e = agentsession.ToolResult{Seq: p.int(), Call: agentsession.CallID(p.str()),
			Status: agentsession.ResultStatus(p.enum(resultWordsOf()))}
	case "cancel_requested":
		e = agentsession.CancelRequested{Seq: p.int()}
	case "close_requested":
		e = agentsession.CloseRequested{Seq: p.int()}
	case "limit_reached":
		e = agentsession.LimitReached{Turn: p.int()}
	case "cancel_applied":
		e = agentsession.CancelApplied{Seq: p.int(), Turn: p.int(), Code: agentsession.TurnCode(p.enum(codeWordsOf()))}
	case "turn_ended":
		e = agentsession.TurnEnded{Seq: p.int(), Turn: p.int(), Code: agentsession.TurnCode(p.enum(codeWordsOf()))}
	case "checkpoint":
		e = agentsession.Checkpoint{Seq: p.int(), CoversTo: p.int()}
	case "rewind_requested":
		e = agentsession.RewindRequested{Seq: p.int(), To: p.int()}
	case "rewound":
		r := agentsession.Rewound{Seq: p.int(), Request: p.int(), CoversTo: p.int()}
		p.word("cleared")
		r.Cleared = p.seqs("reappended")
		p.word("reappended")
		r.Reappended = p.seqs("")
		e = r
	case "session_ended":
		e = agentsession.SessionEnded{Seq: p.int(), Code: agentsession.TurnCode(p.enum(codeWordsOf()))}
	case "child_end_published":
		e = agentsession.ChildEndPublished{Seq: p.int()}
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
		e = agentsession.CompactFailed{}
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
	return wordsOf(int(agentsession.CodeClosed)+1, func(i int) agentsession.TurnCode { return agentsession.TurnCode(i) })
}

func faultWordsOf() []string {
	return wordsOf(int(agentsession.FaultRefusedLoop)+1, func(i int) agentsession.Fault { return agentsession.Fault(i) })
}

// token is a word, or a Go-quoted string already unquoted.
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

// parser reads the fields of one line in order; the first field that fails sets err, and every
// later read answers a zero value.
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

// ids reads quoted ids up to the word stop, or to the end of the line.
func (p *parser) ids(stop string) []agentsession.CallID {
	var ids []agentsession.CallID
	for p.err == nil && p.more() && (p.toks[0].quoted || p.toks[0].text != stop) {
		ids = append(ids, agentsession.CallID(p.str()))
	}
	return ids
}

func (p *parser) seqs(stop string) []int64 {
	var qs []int64
	for p.err == nil && p.more() && (p.toks[0].quoted || p.toks[0].text != stop) {
		qs = append(qs, p.int())
	}
	return qs
}
