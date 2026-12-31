package claudebridge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"hash/maphash"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	ordersMail      = 3
	ordersInputs    = 6
	ordersStates    = 200_000
	ordersStatesEnv = "LEGION_BRIDGE_ORDER_STATES"
	ordersStop      = "stop"
)

var ordersFirst = [ordersMail]string{
	"00000000-0000-4000-8000-000000000001",
	"00000000-0000-4000-8000-000000000002",
	"00000000-0000-4000-8000-000000000003",
}

type orderClock struct{}

func (orderClock) After(time.Duration) <-chan time.Time { return nil }

type orderMessage struct {
	copies, open, place, answered   uint8
	taken, toldNotRun, toldNotKnown bool
	caught, shown, lost, held       bool
	doubted, mayRepeat              bool
}

type orderInput struct {
	message                          uint8
	queued, started, echoed, shown   bool
	dropped, over, unsaid, saidUnrun bool
	passed, named, early, late       bool
	ran, completed, asked            bool
}

type orderWorld struct {
	mail   [ordersMail]orderMessage
	inputs [ordersInputs]orderInput
	given  uint8
	newest uint8

	ownTurn, interrupted, stopping bool

	copies, breaks, pods, stops, turns uint8
}

type orderState struct {
	orderWorld
	bridge *bridge
	uuids  [ordersInputs]string

	fault    string
	cutShort bool
	heard    []InboxAnswer
	gave     []uint8
}

type orderRow struct {
	name                               string
	mail                               string
	copies, breaks, pods, stops, turns uint8
	noResult                           bool
	today, usual                       bool
	unnamed, mistaken                  bool
	earlier, unmarked                  bool
}

type orderWalk struct {
	orderRow
	answers chan InboxAnswer
	seeds   [2]maphash.Seed
	text    []byte
}

type orderStep struct {
	name   string
	change func()
}

func newOrderWalk(row orderRow) *orderWalk {
	return &orderWalk{orderRow: row, answers: make(chan InboxAnswer, 64), seeds: [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}}
}

func orderBridge() *bridge {
	b := &bridge{log: log.New(io.Discard, "", 0), cfg: Config{Clock: orderClock{}}, canCancel: true}
	b.toClaude, b.toShim = &output{writing: true}, &output{writing: true}
	b.frames = shimwire.NewWriter(&b.encoded)
	return b
}

func (w *orderWalk) at(path []uint8) *orderState {
	s := &orderState{bridge: orderBridge()}
	for _, number := range path {
		w.do(s, w.steps(s)[number].change)
	}
	return s
}

func (w *orderWalk) do(s *orderState, change func()) {
	s.fault, s.cutShort, s.heard, s.gave = "", false, nil, nil
	change()
	for waiting := true; waiting; {
		select {
		case answer := <-w.answers:
			s.heard = append(s.heard, answer)
			w.hear(s, answer)
		default:
			waiting = false
		}
	}
	for _, line := range s.bridge.toClaude.pending {
		if bytes.Contains(line.data, []byte(`"subtype":"interrupt"`)) {
			s.interrupted = true
			continue
		}
		var in struct {
			UUID    string `json:"uuid"`
			Request struct {
				Input string `json:"message_uuid"`
			} `json:"request"`
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line.data, &in); err != nil {
			panic(err)
		}
		if in.Request.Input != "" {
			w.ask(s, in.Request.Input)
			continue
		}
		w.give(s, in.Message.Content[0].Text[0]-'0', in.UUID)
	}
	s.bridge.toClaude.pending, s.bridge.toShim.pending = nil, nil
	for m := range uint8(len(w.mail)) {
		if !slices.ContainsFunc(s.bridge.queue, func(d delivery) bool { return d.content == strconv.Itoa(int(m)) }) {
			s.leave(m)
		}
	}
}

var orderUnread = []string{"cfg", "log", "toShim", "toClaude", "frames", "encoded", "reports", "interrupts", "turnOwn", "hasTurnOwn", "turnCarried"}

func (w *orderWalk) key(s *orderState) [2]uint64 {
	w.text = w.text[:0]
	b := reflect.ValueOf(s.bridge).Elem()
	for i := range b.NumField() {
		if !slices.Contains(orderUnread, b.Type().Field(i).Name) {
			w.text = append(w.text, byte(i))
			w.write(s, b.Field(i))
		}
	}
	world := s.orderWorld
	for i := range world.inputs {
		world.inputs[i] = w.kept(world.inputs[i])
	}
	if world.pods == w.pods {
		world.newest = 0
	}
	var key [2]uint64
	for i, seed := range w.seeds {
		key[i] = maphash.Bytes(seed, w.text) ^ maphash.Comparable(seed, world)*31
	}
	return key
}

// Two orders lead to one state where they differ only in what no later step and no rule reads.
func (w *orderWalk) kept(in orderInput) orderInput {
	in.early = in.early && w.today
	if w.today || !w.usual {
		return in
	}
	in.ran = false
	switch {
	case in.asked || in.unsaid || !in.over:
	case in.shown:
		return orderInput{message: in.message, over: true, shown: true}
	case in.dropped:
		return orderInput{message: in.message, over: true, dropped: true, late: in.late, echoed: in.echoed || in.started || in.completed}
	}
	return in
}

func (w *orderWalk) write(s *orderState, v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		w.text = strconv.AppendBool(w.text, v.Bool())
	case reflect.Int, reflect.Int64:
		w.text = append(strconv.AppendInt(w.text, v.Int(), 10), ',')
	case reflect.Uint8, reflect.Uint64:
		w.text = append(strconv.AppendUint(w.text, v.Uint(), 10), ',')
	case reflect.String:
		w.text = append(append(w.text, s.alias(v.String())...), 0)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			w.write(s, v.Field(i))
		}
	case reflect.Slice:
		w.text = append(w.text, '[')
		for i := range v.Len() {
			w.write(s, v.Index(i))
		}
		w.text = append(w.text, ']')
	case reflect.Pointer:
		if !v.IsNil() {
			w.text = append(w.text, '*')
			w.write(s, v.Elem())
		}
	case reflect.Map:
		begin := len(w.text)
		var entries []string
		for all := v.MapRange(); all.Next(); {
			w.write(s, all.Key())
			w.write(s, all.Value())
			entries = append(entries, string(w.text[begin:]))
			w.text = w.text[:begin]
		}
		slices.Sort(entries)
		w.text = append(append(w.text, strings.Join(entries, "")...), '}')
	}
}

func (s *orderState) alias(text string) string {
	if text == "" {
		return text
	}
	if text == s.bridge.turn {
		return "turn"
	}
	if i := slices.Index(ordersFirst[:], text); i >= 0 {
		return "first" + strconv.Itoa(i)
	}
	if i := slices.Index(s.uuids[:s.given], text); i >= 0 {
		return "input" + strconv.Itoa(i)
	}
	return text
}

func (s *orderState) wrong(fault string) { s.fault = cmp.Or(s.fault, fault) }

func (s *orderState) has(is func(in orderInput) bool) bool {
	return slices.ContainsFunc(s.inputs[:s.given], is)
}

func (w *orderWalk) person(m uint8) bool { return w.mail[m] == 'p' || w.mail[m] == 'r' }

func (w *orderWalk) deliver(s *orderState, m uint8) {
	message := &s.mail[m]
	message.copies++
	message.open = message.copies
	if message.place == 0 {
		for _, other := range s.mail {
			message.place = max(message.place, other.place)
		}
		message.place++
	}
	s.bridge.deliver(w.line(m, message.copies))
}

func (w *orderWalk) line(m, copied uint8) delivery {
	d := delivery{id: strconv.Itoa(int(m)) + "." + strconv.Itoa(int(copied)), content: strconv.Itoa(int(m)), answer: w.answers, correlated: !w.today || w.mistaken, notSaid: !w.today && !w.earlier}
	switch w.mail[m] {
	case 'p':
		d.message = "dispatch-" + strconv.Itoa(int(m))
	case 'r':
		d.message = "dispatch-" + strconv.Itoa(int(m)-1)
	}
	switch {
	case w.today || w.mail[m] == 'n':
	case copied == 1:
		d.uuid = ordersFirst[m]
	case w.unnamed:
	default:
		d.repeats = ordersFirst[m]
	}
	return d
}

func (s *orderState) leave(m uint8) {
	place := s.mail[m].place
	s.mail[m].place = 0
	for i := range s.mail {
		if place != 0 && s.mail[i].place > place {
			s.mail[i].place--
		}
	}
}

func (w *orderWalk) hear(s *orderState, answer InboxAnswer) {
	if answer.ID == ordersStop {
		w.hearStop(s, answer)
		return
	}
	m, copied := answer.ID[0]-'0', answer.ID[2]-'0'
	message := &s.mail[m]
	if message.answered&(1<<copied) != 0 {
		s.wrong("one request gets two answers")
	}
	message.answered |= 1 << copied
	message.doubted = message.doubted || answer.Code == "not_known" && message.held
	if answer.Code == codeNotSaid {
		w.unsaid(s, m)
	}
	if answer.Code == "withdrawn" {
		w.unrun(s, m)
	}
	if !answer.OK && copied == message.copies {
		s.leave(m)
	}
	if message.open != copied {
		return
	}
	message.open = 0
	switch {
	case answer.OK:
		message.taken = true
	case answer.Code == "withdrawn":
		message.toldNotRun = true
	case answer.Code != "" && w.today:
		s.wrong("today's plugin gets the code " + answer.Code + ", which it takes for an error")
	case answer.Code == "not_known":
		message.toldNotKnown = true
		if s.pods == 0 && !message.doubted && !s.has(func(in orderInput) bool { return in.message == m && (!in.dropped || in.late) }) {
			s.wrong("\"not known\" is said of a message that Claude Code never got, or said that it cancelled")
		}
	}
}

func (w *orderWalk) unsaid(s *orderState, m uint8) {
	if w.earlier {
		s.wrong("a plugin that does not read not_said gets it")
	}
	if !s.has(func(in orderInput) bool { return in.message == m && !in.dropped }) {
		s.wrong("a message that Claude Code gave back is called a possible repeat")
	}
	s.mail[m].mayRepeat = !w.unmarked
}

func (w *orderWalk) ask(s *orderState, uuid string) {
	in := &s.inputs[slices.Index(s.uuids[:s.given], uuid)]
	if w.today || w.earlier {
		s.wrong("Claude Code is asked for an input whose plugin does not read the answer")
	}
	if in.asked {
		s.wrong("Claude Code is asked for one input twice at once")
	}
	in.asked = true
}

func (w *orderWalk) hearStop(s *orderState, answer InboxAnswer) {
	if !s.stopping {
		s.wrong("one Stop gets two answers")
	}
	s.stopping = false
	if answer.WithdrawnInputs != nil {
		for _, first := range *answer.WithdrawnInputs {
			w.unrun(s, uint8(slices.Index(ordersFirst[:], first)))
		}
	}
	for m := range uint8(len(w.mail)) {
		message := s.mail[m]
		s.mail[m].caught = false
		if !message.caught || message.toldNotRun || message.toldNotKnown || answer.Outcome != "stopped" {
			continue
		}
		dropped := false
		for _, in := range s.inputs[:s.given] {
			if in.message == m {
				dropped = in.dropped
			}
		}
		switch {
		case w.today:
			if s.cutShort && !message.taken {
				s.wrong("a Stop interrupts the turn, and a person's message that it caught comes again to today's plugin")
			}
		case message.shown:
		case dropped:
			s.wrong("a Stop makes Claude Code cancel a person's message, and nobody is told")
		default:
			s.wrong("a Stop keeps a person's message out of the conversation, and nobody is told")
		}
	}
}

func (w *orderWalk) unrun(s *orderState, m uint8) {
	if !w.today && (s.mail[m].shown || s.mail[m].lost) {
		s.wrong("\"not run\" is said of a message that ran")
	}
	for i := range s.inputs[:s.given] {
		if s.inputs[i].message == m {
			s.inputs[i].saidUnrun = true
		}
	}
}

func (w *orderWalk) give(s *orderState, m uint8, uuid string) {
	message := s.mail[m]
	for _, in := range s.inputs[:s.given] {
		switch {
		case w.today || in.message != m || in.dropped || message.mayRepeat && uuid != ordersFirst[m]:
		case in.shown:
			s.wrong("Claude Code gets a message again that is in the conversation already")
		case in.over:
			s.wrong("Claude Code gets a message again after a step that ended without saying whether it took the message")
		default:
			s.wrong("Claude Code gets a message again while it still has it")
		}
	}
	if message.toldNotRun || message.toldNotKnown || message.doubted {
		s.wrong("Claude Code gets a message after its person was told that a Stop caught it")
	}
	if slices.ContainsFunc(s.mail[:], func(other orderMessage) bool { return other.place != 0 && other.place < message.place }) {
		s.wrong("Claude Code gets a message before one that waited in front of it")
	}
	s.leave(m)
	s.inputs[s.given], s.uuids[s.given] = orderInput{message: m}, uuid
	s.given++
	s.gave = append(s.gave, m)
}

func (s *orderState) row(i uint8, state string) {
	s.bridge.fromClaude([]byte(`{"type":"command_lifecycle","command_uuid":"` + s.uuids[i] + `","state":"` + state + `"}`))
}

func (s *orderState) asked(i uint8, isGivenBack bool) {
	s.inputs[i].asked = false
	s.bridge.fromClaude([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"` + cancelPrefix + s.uuids[i] + `","response":{"cancelled":` + strconv.FormatBool(isGivenBack) + `}}}`))
}

func (s *orderState) echo(i uint8) {
	s.inputs[i].echoed = true
	s.inputs[i].named = s.inputs[i].shown
	s.bridge.fromClaude([]byte(`{"type":"user","isReplay":true,"uuid":"` + s.uuids[i] + `"}`))
}

func (s *orderState) start(i uint8) {
	s.inputs[i].started = true
	s.row(i, "started")
	s.bridge.fromClaude([]byte(`{"type":"system","subtype":"init","user_message_uuids":["` + s.uuids[i] + `"]}`))
}

func (s *orderState) result(turns int, interrupted bool, inputs ...string) {
	line := `{"type":"result","subtype":"success"`
	if interrupted {
		line = `{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"aborted_streaming"`
	}
	line += `,"num_turns":` + strconv.Itoa(turns)
	if len(inputs) > 0 {
		line += `,"user_message_uuids":["` + strings.Join(inputs, `","`) + `"]`
	}
	s.cutShort = interrupted
	s.bridge.fromClaude([]byte(line + "}"))
}

func (w *orderWalk) show(s *orderState, i uint8) {
	in := &s.inputs[i]
	message := &s.mail[in.message]
	if message.shown && !w.today && !message.mayRepeat {
		s.wrong("a message stands twice in the conversation")
	}
	if in.saidUnrun && !w.today {
		s.wrong("a message goes into the conversation after \"not run\" was said of it")
	}
	in.shown, message.shown = true, true
	s.newest = in.message + 1
}

func (s *orderState) end(i uint8) {
	in := &s.inputs[i]
	in.over, in.unsaid = true, !in.dropped && !in.named
	s.interrupted = false
}

func (s *orderState) passAll() {
	for i := range s.inputs[:s.given] {
		s.inputs[i].passed = s.inputs[i].passed || !s.inputs[i].over && !s.inputs[i].dropped
	}
}

func orderName(m uint8) string { return "message " + strconv.Itoa(int(m)+1) }

func (s *orderState) name(i uint8) string {
	name, number := orderName(s.inputs[i].message), 1
	for _, earlier := range s.inputs[:i] {
		if earlier.message == s.inputs[i].message {
			number++
		}
	}
	if number > 1 {
		name += "'s input " + strconv.Itoa(number)
	}
	return name
}

func (w *orderWalk) steps(s *orderState) []orderStep {
	steps := make([]orderStep, 0, 12)
	step := func(name string, change func()) { steps = append(steps, orderStep{name, change}) }
	w.mailSteps(s, step)
	for i := range s.given {
		w.inputSteps(s, i, step)
	}
	w.turnSteps(s, step)
	w.stopSteps(s, step)
	w.lifeSteps(s, step)
	return steps
}

func (w *orderWalk) comesAgain(message orderMessage) bool {
	return message.copies > 0 && message.open == 0 && !message.taken && !message.toldNotRun && !message.toldNotKnown && (w.today || !message.shown)
}

func (w *orderWalk) mailSteps(s *orderState, step func(string, func())) {
	for m := range uint8(len(w.mail)) {
		message := s.mail[m]
		if message.held {
			step(orderName(m)+"'s first line comes, after its later copy", func() {
				s.mail[m].held = false
				s.bridge.deliver(w.line(m, 1))
			})
		}
		if message.copies > 0 {
			again, unseen := message, message
			unseen.shown = false
			name := orderName(m) + " comes again"
			if !w.comesAgain(again) && w.comesAgain(unseen) && s.has(func(in orderInput) bool { return in.message == m && in.shown }) {
				again, name = unseen, name+", sent before its line was there"
			}
			if w.comesAgain(again) && s.copies < w.copies {
				step(name, func() {
					s.copies++
					w.deliver(s, m)
				})
			}
			continue
		}
		if m > 0 {
			before := s.mail[m-1]
			isDone := w.comesAgain(before) || before.toldNotRun || before.toldNotKnown
			if before.copies == 0 || w.mail[m] == 'r' && !isDone {
				continue
			}
		}
		name := orderName(m) + map[byte]string{'p': ", a person's,", 'c': ", a card,", 'n': ", a notice that names no input,", 'r': ", a Retry of the one before,"}[w.mail[m]]
		step(name+" comes", func() { w.deliver(s, m) })
		if !w.today && s.copies < w.copies && s.breaks < w.breaks {
			step("the plugin's link breaks before the bridge reads "+name+" and its later copy comes first", func() {
				s.copies++
				s.breaks++
				s.mail[m].copies, s.mail[m].held = 1, true
				w.deliver(s, m)
			})
		}
	}
}

func (w *orderWalk) inputSteps(s *orderState, i uint8, step func(string, func())) {
	in, name, uuid := &s.inputs[i], s.name(i), s.uuids[i]
	if in.asked {
		w.askedSteps(s, i, step)
	}
	if in.queued && in.passed && !in.over && !in.dropped && !in.echoed && !in.shown {
		step("Claude Code says that "+name+" is completed, and sends no result of its own", func() {
			in.completed = true
			s.end(i)
			s.row(i, "completed")
		})
	}
	switch {
	case in.over:
		w.lateSteps(s, i, step)
	case !in.queued:
		step("Claude Code queues "+name, func() {
			in.queued = true
			s.row(i, "queued")
		})
		if !in.echoed && !w.usual {
			step("Claude Code echoes "+name+" before it queues it", func() {
				in.early = true
				s.echo(i)
			})
		}
	case in.dropped:
		step("the result names "+name+" with no turn", func() {
			interrupted := s.interrupted
			s.end(i)
			s.result(0, interrupted, uuid)
		})
	case !in.started && !in.shown:
		w.freshSteps(s, i, step)
	default:
		w.runningSteps(s, i, step)
	}
}

func (w *orderWalk) askedSteps(s *orderState, i uint8, step func(string, func())) {
	in, name := &s.inputs[i], s.name(i)
	step("Claude Code answers that it does not give back "+name, func() { s.asked(i, false) })
	if in.dropped || in.started || in.shown || in.completed {
		return
	}
	giveBack := func() { in.dropped, in.late, in.unsaid = true, true, false }
	step("Claude Code cancels "+name+", and answers that it gives it back", func() {
		giveBack()
		s.row(i, "cancelled")
		s.asked(i, true)
	})
	if w.usual {
		return
	}
	step("Claude Code answers that it gives back "+name+", and then says that it is cancelled", func() {
		giveBack()
		s.asked(i, true)
		s.row(i, "cancelled")
	})
}

func (w *orderWalk) freshSteps(s *orderState, i uint8, step func(string, func())) {
	in, name, uuid := &s.inputs[i], s.name(i), s.uuids[i]
	if !in.echoed {
		step("Claude Code echoes "+name+" before it starts it", func() {
			in.early = true
			s.echo(i)
		})
	}
	if !in.echoed && s.ownTurn {
		step("Claude Code takes "+name+" into the turn that runs, and echoes it", func() {
			w.show(s, i)
			s.echo(i)
		})
	}
	if !in.echoed && s.ownTurn && !w.today {
		step("Claude Code takes "+name+" into the turn that runs, and has not echoed it yet", func() { w.show(s, i) })
	}
	if !s.ownTurn && !s.has(func(other orderInput) bool { return other.started && !other.over }) {
		step("Claude Code starts "+name, func() { s.start(i) })
	}
	step("Claude Code cancels "+name+" before it starts it", func() {
		in.dropped = true
		in.over = in.passed || w.noResult
		s.row(i, "cancelled")
	})
	if !s.interrupted {
		return
	}
	step("the interrupted result names "+name+" with no turn, before any word that it is cancelled", func() {
		s.end(i)
		s.result(0, true, uuid)
	})
	if !in.passed && !s.ownTurn {
		step("the interrupted result names nobody, before any word about "+name, func() {
			s.interrupted = false
			s.passAll()
			s.result(0, true)
		})
	}
}

func (w *orderWalk) runningSteps(s *orderState, i uint8, step func(string, func())) {
	in, name, uuid := &s.inputs[i], s.name(i), s.uuids[i]
	for _, interrupted := range []bool{false, true} {
		if interrupted && !s.interrupted {
			continue
		}
		result := map[bool]string{true: "the interrupted result", false: "the result"}[interrupted]
		if !in.started {
			step(result+" of that turn names "+name+" beside another input", func() {
				s.end(i)
				s.ownTurn = false
				s.result(2, interrupted, "another-input", uuid)
			})
			continue
		}
		if in.shown {
			step(result+" says that "+name+" ran", func() {
				s.end(i)
				in.unsaid, in.ran = false, true
				s.result(1, interrupted, uuid)
			})
		} else if interrupted {
			step(result+" names "+name+" with no turn", func() {
				s.end(i)
				s.result(0, true, uuid)
			})
		}
		step(result+" of "+name+"'s turn names nobody", func() {
			s.end(i)
			in.unsaid, in.ran = in.unsaid && !in.completed, true
			s.result(0, interrupted)
		})
	}
	if in.started && in.echoed && !in.passed && !in.completed && !w.usual {
		step("Claude Code says that "+name+" is completed, before its result", func() { w.complete(s, i) })
	}
	switch {
	case in.shown && !in.echoed:
		step("Claude Code echoes "+name+", which it took into its turn", func() { s.echo(i) })
	case in.shown:
	case in.echoed:
		step(name+" goes into the conversation", func() { w.show(s, i) })
	default:
		step(name+" goes into the conversation, and Claude Code echoes it", func() {
			w.show(s, i)
			s.echo(i)
		})
	}
}

func (w *orderWalk) complete(s *orderState, i uint8) {
	in := &s.inputs[i]
	in.completed, in.unsaid = true, false
	if !in.shown {
		w.show(s, i)
	}
	s.row(i, "completed")
}

func (w *orderWalk) lateSteps(s *orderState, i uint8, step func(string, func())) {
	in, name := &s.inputs[i], s.name(i)
	if in.ran && in.echoed && !in.completed && !w.usual {
		step("Claude Code says that "+name+" is completed, after its result", func() { w.complete(s, i) })
	}
	if in.shown && !in.echoed && in.unsaid {
		step("Claude Code echoes "+name+" after the result that named it", func() {
			in.unsaid = false
			s.echo(i)
		})
	}
	if in.shown {
		return
	}
	hasBegun := in.started || in.completed
	if !in.echoed && !hasBegun {
		step("Claude Code echoes "+name+" after its step, and has not started it", func() { s.echo(i) })
	}
	if !in.unsaid {
		return
	}
	if hasBegun {
		step(name+" goes into the conversation late, and Claude Code echoes it", func() {
			in.unsaid = false
			w.show(s, i)
			s.echo(i)
		})
	}
	if in.completed {
		return
	}
	if in.started {
		step("Claude Code says late that it cancelled "+name+", which it had started", func() { s.row(i, "cancelled") })
		return
	}
	if !in.echoed && s.ownTurn {
		step("Claude Code takes "+name+" late into the turn that runs, and echoes it", func() {
			in.over, in.unsaid = false, false
			w.show(s, i)
			s.echo(i)
		})
	}
	if !in.echoed && s.ownTurn && !w.today {
		step("Claude Code takes "+name+" late into the turn that runs, and has not echoed it yet", func() {
			in.over, in.unsaid = false, false
			w.show(s, i)
		})
	}
	if !s.ownTurn && !s.has(func(other orderInput) bool { return other.started && !other.over }) {
		step("Claude Code starts "+name+" late", func() {
			in.over, in.unsaid = false, false
			s.start(i)
		})
	}
	step("Claude Code says late that it cancelled "+name, func() {
		in.dropped, in.late, in.unsaid = true, true, false
		s.row(i, "cancelled")
	})
}

func (w *orderWalk) turnSteps(s *orderState, step func(string, func())) {
	runs := s.has(func(in orderInput) bool { return in.started && !in.over })
	folded := s.has(func(in orderInput) bool { return in.shown && !in.over })
	if !s.ownTurn && !runs && s.turns < w.turns {
		step("Claude Code starts a turn of its own", func() {
			s.turns++
			s.ownTurn = true
			s.bridge.fromClaude([]byte(`{"type":"system","subtype":"init"}`))
		})
	}
	if !s.ownTurn || folded {
		return
	}
	waits := s.has(func(in orderInput) bool { return !in.over && !in.dropped })
	step("the turn of its own ends", func() {
		s.ownTurn, s.interrupted = false, s.interrupted && waits
		s.passAll()
		s.result(1, false)
	})
	if s.interrupted {
		step("the turn of its own ends, interrupted", func() {
			s.ownTurn, s.interrupted = false, false
			s.passAll()
			s.result(1, true)
		})
	}
}

func (w *orderWalk) stopSteps(s *orderState, step func(string, func())) {
	if s.stopping {
		step("the three seconds of the Stop pass", func() { s.bridge.answerStop("not_taken", nil, nil) })
	}
	if s.stopping || s.bridge.turn == "" || s.stops == w.stops {
		return
	}
	step("a person presses Stop", func() {
		s.stops++
		s.stopping = true
		for m := range uint8(len(w.mail)) {
			message := &s.mail[m]
			isHere := message.place != 0 || s.has(func(in orderInput) bool { return in.message == m && !in.over })
			message.caught = w.person(m) && !message.shown && (message.open != 0 || message.taken && isHere && !w.today)
		}
		s.bridge.requestStop(stopRequest{id: ordersStop, turn: s.bridge.turn, answer: w.answers}, false)
	})
}

func (w *orderWalk) lifeSteps(s *orderState, step func(string, func())) {
	open := slices.ContainsFunc(s.mail[:], func(message orderMessage) bool { return message.open != 0 })
	awaited := !w.today && slices.ContainsFunc(s.mail[:], func(message orderMessage) bool { return message.taken && !message.shown })
	lose := func(restarted bool) {
		for m := range s.mail {
			message := &s.mail[m]
			message.open, message.caught, message.taken = 0, false, message.taken && (w.today || !restarted)
		}
	}
	if open && s.breaks < w.breaks {
		step("the plugin's link breaks", func() {
			s.breaks++
			lose(false)
		})
	}
	if awaited && s.breaks < w.breaks {
		step("the plugin starts again", func() {
			s.breaks++
			lose(true)
		})
	}
	if s.pods == w.pods {
		return
	}
	replace := func() {
		lose(true)
		mail := s.mail
		for m := range mail {
			mail[m].place, mail[m].held, mail[m].doubted = 0, false, false
		}
		s.orderWorld = orderWorld{mail: mail, copies: s.copies, breaks: s.breaks, pods: s.pods + 1, stops: s.stops, turns: s.turns}
		s.uuids, s.bridge = [ordersInputs]string{}, orderBridge()
	}
	if open || awaited {
		step("the pod is replaced, and a new bridge starts", replace)
	}
	if s.newest != 0 {
		step("the pod is replaced before the last line is saved, and a new bridge starts", func() {
			last := &s.mail[s.newest-1]
			last.shown, last.lost = false, true
			replace()
		})
	}
}

func (w *orderWalk) rest(s *orderState, path []uint8) string {
	busy := func(in orderInput) bool { return !in.over }
	isAsked := func(in orderInput) bool { return in.asked }
	if s.stopping || s.ownTurn || s.has(busy) || s.has(isAsked) {
		return ""
	}
	if w.today {
		early := s.has(func(in orderInput) bool { return in.early })
		if !early && slices.ContainsFunc(s.mail[:], func(message orderMessage) bool { return message.open != 0 && message.place == 0 }) {
			return "a request of today's plugin stays open after its step, and holds up each later answer"
		}
		return ""
	}
	if s.bridge.turn != "" {
		return "the bridge holds a turn open that Claude Code has ended"
	}
	if len(s.bridge.queue) > 0 {
		return "mail waits at the bridge, and no turn runs"
	}
	for m := range uint8(len(w.mail)) {
		message := s.mail[m]
		unsaid := s.has(func(in orderInput) bool { return in.message == m && in.unsaid })
		if message.open != 0 && !unsaid {
			return "a request waits for ever, though Claude Code said what became of the message"
		}
		if message.open != 0 && !w.earlier {
			return "a request waits until Claude Code ends, and nobody asked for its message back"
		}
		if message.taken && !message.shown && !unsaid {
			return "\"taken\" is said of a message that Claude Code then cancelled, so the plugin waits for ever for its line"
		}
		if !w.comesAgain(message) {
			continue
		}
		again := w.at(path)
		for range 3 {
			if again.fault == "" && w.comesAgain(again.mail[m]) {
				w.do(again, func() { w.deliver(again, m) })
			}
			for again.fault == "" && (again.has(busy) || again.has(isAsked)) {
				w.do(again, func() {
					if i := slices.IndexFunc(again.inputs[:again.given], isAsked); i >= 0 {
						again.asked(uint8(i), false)
						return
					}
					w.run(again, again.given-1)
				})
			}
		}
		if again.fault != "" {
			return again.fault
		}
		if w.comesAgain(again.mail[m]) {
			return "the bridge refuses each later copy, so the message shows to nobody"
		}
	}
	return ""
}

func (w *orderWalk) run(s *orderState, i uint8) {
	switch in := &s.inputs[i]; {
	case !in.queued:
		in.queued = true
		s.row(i, "queued")
	case !in.started:
		s.start(i)
	case !in.shown:
		w.show(s, i)
		s.echo(i)
	default:
		s.end(i)
		s.result(1, false, s.uuids[i])
	}
}

type orderNode struct {
	parent int32
	step   uint8
}

type orderFault struct {
	text  string
	count int
	path  []uint8
	last  string
}

func (w *orderWalk) all(most int) (states int, faults []*orderFault) {
	nodes := []orderNode{{parent: -1}}
	seen := map[[2]uint64]struct{}{w.key(w.at(nil)): {}}
	fails := func(path []uint8, last, text string) {
		if at := slices.IndexFunc(faults, func(f *orderFault) bool { return f.text == text }); at >= 0 {
			faults[at].count++
			return
		}
		faults = append(faults, &orderFault{text, 1, path, last})
	}
	for node := 0; node < len(nodes); node++ {
		var path []uint8
		for at := nodes[node]; at.parent >= 0; at = nodes[at.parent] {
			path = append(path, at.step)
		}
		slices.Reverse(path)
		state := w.at(path)
		if text := w.rest(state, path); text != "" {
			fails(path, "(nothing else happens)", text)
			continue
		}
		for number := range w.steps(state) {
			next := state
			if number > 0 {
				next = w.at(path)
			}
			step := w.steps(next)[number]
			w.do(next, step.change)
			if next.fault != "" {
				fails(path, step.name, next.fault)
				continue
			}
			key := w.key(next)
			if _, known := seen[key]; !known {
				seen[key] = struct{}{}
				nodes = append(nodes, orderNode{int32(node), uint8(number)})
			}
		}
		if len(nodes) > most {
			return len(nodes), append(faults, &orderFault{text: "the walk is cut, so it proves nothing"})
		}
	}
	return len(nodes), faults
}

func (w *orderWalk) words(fault *orderFault) string {
	s := &orderState{bridge: orderBridge()}
	var words []string
	for _, number := range fault.path {
		step := w.steps(s)[number]
		words = append(words, step.name)
		w.do(s, step.change)
	}
	return strings.Join(append(words, fault.last), "\n    ")
}

var orderRows = []orderRow{
	{name: "a person's message", mail: "p", copies: 1, breaks: 1, stops: 1, turns: 1, usual: true},
	{name: "a person's message and rare orders", mail: "p", copies: 1, breaks: 1, stops: 1},
	{name: "a card", mail: "c", copies: 1, breaks: 1, stops: 1, turns: 1, usual: true},
	{name: "a card and rare orders", mail: "c", copies: 1, breaks: 1, stops: 1},
	{name: "a notice that names no input", mail: "n", copies: 1, stops: 1, turns: 1},
	{name: "a person's message and a new pod", mail: "p", copies: 1, pods: 1, stops: 1, turns: 1, usual: true},
	{name: "two messages of a person", mail: "pp", stops: 1, usual: true},
	{name: "a card before a person's message", mail: "cp", stops: 1, usual: true},
	{name: "a plugin that does not read not_said, a person's message", mail: "p", copies: 1, breaks: 1, stops: 1, turns: 1, usual: true, earlier: true},
	{name: "today's plugin, a person's message", mail: "p", copies: 1, stops: 1, turns: 1, today: true},
	{name: "today's plugin, a card before a person's message", mail: "cp", stops: 1, today: true, usual: true},
	{name: "today's plugin, two messages of a person", mail: "pp", stops: 1, today: true, usual: true},
}

var wideOrderRows = []orderRow{
	{name: "every order of a person's message", mail: "p", copies: 1, breaks: 1, pods: 1, stops: 1, turns: 1},
	{name: "every order of a card", mail: "c", copies: 1, breaks: 1, pods: 1, stops: 1, turns: 1},
	{name: "every order of two messages of a person", mail: "pp", stops: 1},
	{name: "every order of a card before a person's message", mail: "cp", stops: 1},
	{name: "a plugin that does not read not_said, every order of a person's message", mail: "p", copies: 1, breaks: 1, pods: 1, stops: 1, turns: 1, earlier: true},
	{name: "today's plugin, every order of two messages of a person", mail: "pp", stops: 1, today: true},
	{name: "today's plugin, every order of a card before a person's message", mail: "cp", stops: 1, today: true},
	{name: "two copies and two Stops", mail: "p", copies: 2, breaks: 2, stops: 2, turns: 1},
	{name: "a card, two copies and two Stops", mail: "c", copies: 2, breaks: 2, stops: 2, turns: 1},
	{name: "two new pods", mail: "p", copies: 2, breaks: 1, pods: 2, stops: 1, turns: 1},
	{name: "a Retry", mail: "pr", copies: 1, breaks: 1, pods: 1, stops: 2, turns: 1},
	{name: "two messages of a person, and one comes again", mail: "pp", copies: 1, breaks: 1, stops: 1, turns: 1},
	{name: "a card before a person's message, and one comes again", mail: "cp", copies: 1, breaks: 1, stops: 1, turns: 1},
	{name: "a person's message before a card, and one comes again", mail: "pc", copies: 1, breaks: 1, stops: 1, turns: 1},
	{name: "three messages", mail: "pcp", stops: 1, turns: 1},
	{name: "today's plugin, a person's message and a broken link", mail: "p", copies: 1, breaks: 1, stops: 1, turns: 1, today: true},
	{name: "today's plugin, a card", mail: "c", copies: 1, breaks: 1, stops: 1, turns: 1, today: true},
	{name: "today's plugin, two messages of a person, and one comes again", mail: "pp", copies: 1, stops: 2, turns: 1, today: true},
	{name: "today's plugin, a card before a person's message, and one comes again", mail: "cp", copies: 1, stops: 1, turns: 1, today: true},
	{name: "today's plugin, a person's message before a card, and one comes again", mail: "pc", copies: 1, stops: 1, turns: 1, today: true},
}

func TestNoOrderOfEventsBreaksARuleOfDelivery(t *testing.T) {
	t.Parallel()
	rows, most := orderRows, ordersStates
	if states := os.Getenv(ordersStatesEnv); states != "" {
		var err error
		if most, err = strconv.Atoi(states); err != nil {
			t.Fatalf("%s holds %q, want a number of states", ordersStatesEnv, states)
		}
		rows = slices.Concat(orderRows, wideOrderRows)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			began, w := time.Now(), newOrderWalk(row)
			states, faults := w.all(most)
			for _, fault := range faults {
				t.Errorf("%s (%d times); the shortest order:\n    %s", fault.text, fault.count, w.words(fault))
			}
			t.Logf("%s: %d states in %s", row.name, states, time.Since(began).Round(time.Millisecond))
		})
	}
}

func TestTheWalkSeesAFault(t *testing.T) {
	t.Parallel()
	for _, control := range []struct {
		row   orderRow
		fault string
	}{
		{orderRow{name: "a later copy does not name the first input", mail: "p", copies: 1, breaks: 1, unnamed: true}, "Claude Code gets a message again that is in the conversation already"},
		{orderRow{name: "Claude Code cancels a message, and never sends a result", mail: "p", noResult: true}, "the bridge holds a turn open that Claude Code has ended"},
		{orderRow{name: "a repeat does not say that it may be one", mail: "p", copies: 1, unmarked: true}, "Claude Code gets a message again after a step that ended without saying whether it took the message"},
		{orderRow{name: "the bridge takes today's plugin for the new one", mail: "p", stops: 1, today: true, mistaken: true}, "today's plugin gets the code not_known, which it takes for an error"},
	} {
		t.Run(control.row.name, func(t *testing.T) {
			t.Parallel()
			states, faults := newOrderWalk(control.row).all(ordersStates)
			if !slices.ContainsFunc(faults, func(f *orderFault) bool { return f.text == control.fault }) {
				t.Fatalf("the walk does not find %q in %d states", control.fault, states)
			}
		})
	}
}

const (
	ordersOwn    = "Claude Code starts a turn of its own"
	ordersCut    = "the turn of its own ends, interrupted"
	ordersComes  = "message 1, a person's, comes"
	ordersQueues = "Claude Code queues message 1"
	ordersEchoes = "Claude Code echoes message 1 before it starts it"
	ordersStarts = "Claude Code starts message 1"
	ordersShows  = "message 1 goes into the conversation, and Claude Code echoes it"
	ordersCancel = "Claude Code cancels message 1 before it starts it"
	ordersNoTurn = "the result names message 1 with no turn"
	ordersNobody = "the result of message 1's turn names nobody"
	ordersRan    = "the result says that message 1 ran"
	ordersPress  = "a person presses Stop"
	ordersEarly  = "the interrupted result names message 1 with no turn, before any word that it is cancelled"
	ordersUnsaid = "the interrupted result names message 1 with no turn"
	ordersBroken = "the interrupted result of message 1's turn names nobody"
	ordersRanCut = "the interrupted result says that message 1 ran"
	ordersPass   = "the three seconds of the Stop pass"
)

var orderPlaces = []struct {
	name  string
	steps []string
	ends  [][]string
}{
	{name: "it was never at this bridge"},
	{name: "it waits at the bridge", steps: []string{ordersOwn, ordersComes}, ends: [][]string{{ordersCut}, {"the turn of its own ends"}, {ordersPass}}},
	{name: "Claude Code got it, and has said nothing", steps: []string{ordersComes}, ends: [][]string{{ordersQueues, ordersCancel, ordersNoTurn}, {ordersPass}}},
	{name: "Claude Code queued it", steps: []string{ordersComes, ordersQueues}, ends: [][]string{{ordersCancel, ordersNoTurn}, {ordersEarly}, {ordersStarts, ordersUnsaid}, {ordersStarts, ordersShows, ordersRan}}},
	{name: "Claude Code echoed it, and has not started it", steps: []string{ordersComes, ordersQueues, ordersEchoes}, ends: [][]string{{ordersCancel, ordersNoTurn}, {ordersEarly}, {ordersStarts, ordersUnsaid}}},
	{name: "Claude Code started it", steps: []string{ordersComes, ordersQueues, ordersStarts}, ends: [][]string{{ordersUnsaid}, {ordersBroken}, {ordersNobody}, {ordersShows, ordersRanCut}, {ordersPass, ordersUnsaid}}},
	{name: "it is in the conversation", steps: []string{ordersComes, ordersQueues, ordersStarts, ordersShows}, ends: [][]string{{ordersRanCut}, {ordersRan}}},
	{name: "it ran", steps: []string{ordersComes, ordersQueues, ordersStarts, ordersShows, ordersRan}},
	{name: "its step ended without a word about it", steps: []string{ordersComes, ordersQueues, ordersStarts, ordersNobody}},
	{name: "Claude Code cancelled it", steps: []string{ordersComes, ordersQueues, ordersCancel, ordersNoTurn}},
	{name: "Claude Code cancelled it at a Stop", steps: []string{ordersComes, ordersQueues, ordersPress, ordersCancel, ordersNoTurn}},
	{name: "Claude Code echoed it, and cancelled it at a Stop", steps: []string{ordersComes, ordersQueues, ordersEchoes, ordersPress, ordersCancel, ordersNoTurn}},
	{name: "a Stop left it unsaid", steps: []string{ordersComes, ordersQueues, ordersStarts, ordersPress, ordersUnsaid}},
	{name: "a Stop took it out of the bridge's queue", steps: []string{ordersOwn, ordersComes, ordersPress, ordersCut}},
}

type orderLine struct {
	name          string
	uuid, repeats string
	stops         bool
}

func (w *orderWalk) take(t *testing.T, s *orderState, name string) {
	t.Helper()
	for _, step := range w.steps(s) {
		if step.name == name {
			w.do(s, step.change)
			return
		}
	}
	t.Fatalf("no step %q here", name)
}

func orderAnswer(answer InboxAnswer, today bool) string {
	if today {
		answer.WithdrawnInputs = nil
	}
	word := cmp.Or(answer.Code, answer.Outcome, map[bool]string{true: "taken", false: "not taken"}[answer.OK])
	for _, named := range []*[]string{answer.Withdrawn, answer.WithdrawnInputs} {
		if named != nil {
			word += " [" + strings.Join(*named, " ") + "]"
		}
	}
	return word
}

func orderAnswers(t *testing.T, today bool) (rows []string) {
	t.Helper()
	row := orderRow{mail: "pr", copies: 1, stops: 2, turns: 2, today: today}
	lines := []orderLine{{name: "nothing more"}, {name: "a later copy", repeats: ordersFirst[0]}, {name: "a later copy, and then a Stop", repeats: ordersFirst[0], stops: true}, {name: "a Stop", stops: true}}
	if !today {
		lines = append(lines, orderLine{name: "a line with the same input", uuid: ordersFirst[0]}, orderLine{name: "a Retry, with an input of its own", uuid: ordersFirst[1]})
	}
	for _, place := range orderPlaces {
		for _, line := range lines {
			ends, comes := place.ends, line.uuid != "" || line.repeats != ""
			own := line.stops && len(ends) == 0
			switch {
			case own && !comes:
				continue
			case own:
				ends = [][]string{{ordersCut}}
			case !line.stops:
				ends = [][]string{nil}
			}
			for _, end := range ends {
				w := newOrderWalk(row)
				s := &orderState{bridge: orderBridge()}
				heard, gave := map[string]string{}, "-"
				listen := func() {
					for _, answer := range s.heard {
						heard[answer.ID] = orderAnswer(answer, today)
					}
					if len(s.gave) > 0 {
						gave = "gets an input"
					}
				}
				for _, name := range place.steps {
					w.take(t, s, name)
					if !comes && !line.stops {
						listen()
					}
				}
				if own {
					w.take(t, s, ordersOwn)
				}
				if comes {
					d := delivery{id: "1.1", message: "dispatch-0", content: "1", answer: w.answers, correlated: !today, notSaid: !today}
					if !today {
						d.uuid, d.repeats = line.uuid, line.repeats
					}
					w.do(s, func() { s.bridge.deliver(d) })
					listen()
				}
				if line.stops {
					for _, name := range append([]string{ordersPress}, end...) {
						w.take(t, s, name)
						listen()
					}
				}
				rows = append(rows, strings.Join([]string{map[bool]string{true: "today's plugin", false: "the new plugin"}[today], place.name, line.name,
					cmp.Or(strings.Join(end, "; "), "-"), cmp.Or(heard["1.1"], "-"), cmp.Or(heard["0.1"], "-"), cmp.Or(heard[ordersStop], "-"), gave}, "\t"))
			}
		}
	}
	return rows
}

func TestBridgeAnswersByWhereTheMessageIs(t *testing.T) {
	t.Parallel()
	rows := []string{"plugin\twhere the first copy is\twhat comes\thow the turn ends\tits answer\tthe first copy's answer\tthe Stop's answer\tClaude Code"}
	got := strings.Join(slices.Concat(rows, orderAnswers(t, false), orderAnswers(t, true)), "\n") + "\n"
	want, err := os.ReadFile(filepath.Join("testdata", "inbox-answers.tsv"))
	if err != nil || got != string(want) {
		t.Fatalf("the bridge's answers are not those of testdata/inbox-answers.tsv (%v); they are:\n%s", err, got)
	}
}
