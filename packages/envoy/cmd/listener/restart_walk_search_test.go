package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type walkStateKey [16]byte

// walkShape writes a state as bytes that are the same for two states from which the same orders
// follow with the same answers. It names a pointer, an id and a creation time by its first use. The
// listener only compares sequences, marks and revisions, each with its own kind. So a sequence is
// its rank, and a mark or a revision is its place among those that a later event can still bring:
// the mark of a read that is under way, or the revision of a change that is not heard yet.
type walkShape struct {
	text      []byte
	sequences []uint64
	at        []int
	names     map[any]int
	marks     []uint64
	revisions []uint64
}

func (s *walkShape) name(of any) {
	id, seen := s.names[of]
	if !seen {
		id = len(s.names)
		s.names[of] = id
	}
	s.text = append(strconv.AppendInt(append(s.text, '#'), int64(id), 36), ' ')
}

func (s *walkShape) place(number uint64, among []uint64) {
	before, same := 0, byte('<')
	for _, other := range among {
		switch {
		case other < number:
			before++
		case other == number:
			same = '='
		}
	}
	s.text = append(s.text, byte('a'+before), same)
}

func (s *walkShape) number(field string, number uint64) {
	switch field {
	case "at", "mark", "lookedAt", "noneAt", "listedAt", "endedAt", "landedAt":
		s.place(number, s.marks)
	case "revision", "recordAt":
		s.place(number, s.revisions)
	default:
		if number == 0 {
			s.text = append(s.text, '0')
			return
		}
		s.sequences, s.at = append(s.sequences, number), append(s.at, len(s.text))
		s.text = append(s.text, 0, 0)
	}
}

var (
	walkTime = reflect.TypeFor[time.Time]()
	walkRun  = reflect.TypeFor[*relayRun]()
)

func (s *walkShape) add(field string, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			s.text = append(s.text, '-')
			return
		}
		if v.Type() == walkRun {
			s.name(v.Elem().FieldByName("id").String())
			return
		}
		address := v.Pointer()
		_, seen := s.names[address]
		s.name(address)
		if !seen {
			s.add(field, v.Elem())
		}
	case reflect.Struct:
		if v.Type() == walkTime {
			switch {
			case v.IsZero():
				s.text = append(s.text, '-')
			case field == "ended":
				s.text = append(s.text, '+')
			default:
				s.name([2]int64{int64(v.Field(0).Uint()), v.Field(1).Int()})
			}
			return
		}
		for i := range v.NumField() {
			s.add(v.Type().Field(i).Name, v.Field(i))
		}
	case reflect.Slice:
		s.text = append(s.text, '[')
		for i := range v.Len() {
			s.add(field, v.Index(i))
		}
		s.text = append(s.text, ']')
	case reflect.Map:
		keys := v.MapKeys()
		if len(keys) > 1 {
			panic(fmt.Sprintf("the walk's state holds a map of %d keys: %s", len(keys), v.Type()))
		}
		s.text = append(s.text, '{')
		for _, key := range keys {
			s.add(field, v.MapIndex(key))
		}
		s.text = append(s.text, '}')
	case reflect.String:
		if text := v.String(); strings.HasPrefix(text, "run-") || strings.HasPrefix(text, "session~") || len(text) == 22 {
			s.name(text)
		} else {
			s.text = append(append(s.text, text...), ' ')
		}
	case reflect.Uint64:
		s.number(field, v.Uint())
	case reflect.Bool:
		s.text = strconv.AppendBool(s.text, v.Bool())
	case reflect.Int, reflect.Int64:
		s.text = append(strconv.AppendInt(s.text, v.Int(), 36), ' ')
	case reflect.Uint8, reflect.Uint32:
		s.text = append(strconv.AppendUint(s.text, v.Uint(), 36), ' ')
	case reflect.Interface:
		s.text = strconv.AppendBool(s.text, v.IsNil())
	case reflect.Func, reflect.Chan:
		s.text = append(s.text, '-')
	default:
		panic("the walk's state holds a " + v.Type().String())
	}
}

// walkState is what a state is made of.
type walkState struct {
	run      *walkPass
	current  *walkConsumer
	recorded string
	open     *walkOperation
	pending  bool
	adrift   *walkCreate
	undead   *walkConsumer
	entry    walkEntry
	unheard  []walkChange
	bound    bool
	revision uint64
	listed   *walkConsumer
	listedAt uint64
	slow     *walkSlowCreate
	passing  *walkPassing
	oracle   walkOracle
	seen     *consumerSeen
	ran      map[string]relayRan
	record   *relayRecord
	creating *consumerCreate
}

func (w *walk) state() (state walkState, marks, revisions []uint64) {
	looks := &w.p.relays.looks
	state = walkState{run: w.run, current: w.current, recorded: w.recorded, open: w.open, pending: w.pending, adrift: w.adrift, undead: w.undead,
		entry: w.entry, unheard: w.unheard, bound: w.bound, revision: w.revision, listed: w.listed, listedAt: w.listedAt, slow: w.slow,
		passing: w.passing, oracle: *w.o, seen: looks.seen[walkSessionID], ran: looks.ran, creating: w.p.slow}
	if w.p.run != nil {
		state.record = w.p.run.relay
	}
	if w.listed != nil {
		marks = append(marks, w.listedAt)
	}
	if w.passing != nil && !w.passing.looked {
		marks = append(marks, w.passing.at, w.passing.mark)
	}
	if w.slow != nil && w.slow.ended {
		marks = append(marks, w.slow.endedAt, w.p.slow.landedAt)
	}
	for _, change := range w.unheard {
		revisions = append(revisions, change.revision)
	}
	return state, marks, revisions
}

func (w *walk) key() (key walkStateKey) {
	state, marks, revisions := w.state()
	s := &walkShape{names: map[any]int{}, text: make([]byte, 0, 2048), marks: marks, revisions: revisions}
	s.add("", reflect.ValueOf(state))
	ranks := slices.Clone(s.sequences)
	slices.Sort(ranks)
	ranks = slices.Compact(ranks)
	for i, number := range s.sequences {
		rank, _ := slices.BinarySearch(ranks, number)
		binary.BigEndian.PutUint16(s.text[s.at[i]:], uint16(rank+1))
	}
	sum := sha256.Sum256(s.text)
	copy(key[:], sum[:])
	return key
}

type walkFault struct {
	order []string
	wrong string
	seen  int
}

type walkSearch struct {
	mode    walkMode
	states  map[walkStateKey]struct{}
	played  int
	capped  int
	longest int
	faults  map[string]*walkFault
}

// walkOrder is an order of events, which leads to one state.
type walkOrder struct {
	before *walkOrder
	event  walkEvent
	length int
}

func (o *walkOrder) then(event walkEvent) *walkOrder {
	return &walkOrder{before: o, event: event, length: o.length + 1}
}

func (o *walkOrder) events() (events []walkEvent) {
	for ; o.before != nil; o = o.before {
		events = append(events, o.event)
	}
	slices.Reverse(events)
	return events
}

func replayWalk(mode walkMode, order *walkOrder) *walk {
	w := newWalk(mode)
	for _, event := range order.events() {
		w.plays(event)
	}
	return w
}

var walkNumbers = regexp.MustCompile(`[0-9]+|relay:\S+`)

func (s *walkSearch) fails(order *walkOrder, last string, wrong []string) {
	class := walkNumbers.ReplaceAllString(wrong[0], "n")
	if held := s.faults[class]; held != nil {
		held.seen++
		return
	}
	fault := &walkFault{wrong: strings.Join(wrong, "; "), seen: 1}
	for _, event := range order.events() {
		fault.order = append(fault.order, event.name)
	}
	fault.order = append(fault.order, last)
	s.faults[class] = fault
}

// searchWalk plays every order that holds at most this many choices, those with fewer first. It goes
// on from each state once, and not at all from an order that went wrong, and it ends each order in
// each way that makes the listener forget the session.
func searchWalk(mode walkMode, choices int) *walkSearch {
	s := &walkSearch{mode: mode, states: map[walkStateKey]struct{}{newWalk(mode).key(): {}}, faults: map[string]*walkFault{}}
	level := []*walkOrder{{}}
	for spent := 0; len(level) > 0; spent++ {
		var next []*walkOrder
		for len(level) > 0 {
			order := level[0]
			level = level[1:]
			s.longest = max(s.longest, order.length)
			for _, event := range replayWalk(mode, order).events() {
				if event.choice && spent == choices {
					continue
				}
				w := replayWalk(mode, order)
				s.played++
				if wrong := w.plays(event); len(wrong) > 0 {
					s.fails(order, event.name, wrong)
					continue
				}
				if !w.within() {
					s.capped++
					continue
				}
				key := w.key()
				if _, seen := s.states[key]; seen {
					continue
				}
				s.states[key] = struct{}{}
				longer := order.then(event)
				if event.choice {
					next = append(next, longer)
				} else {
					level = append(level, longer)
				}
				for i, closing := range closings {
					if i > 0 {
						w = replayWalk(mode, longer)
					}
					if wrong := w.closes(closing.end, closing.then); len(wrong) > 0 {
						s.fails(longer, closing.name, wrong)
					}
				}
			}
		}
		level = next
	}
	return s
}

func TestTheRestartCountInEveryShortOrder(t *testing.T) {
	t.Parallel()
	choices := 3
	if text := os.Getenv("WALK_DEPTH"); text != "" {
		choices, _ = strconv.Atoi(text)
	}
	for _, mode := range []walkMode{walkFixed, walkFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			s := searchWalk(mode, choices)
			t.Logf("%d states, %d events played, %d past the caps, %d choices, longest order %d, in %s", len(s.states), s.played, s.capped, choices, s.longest, time.Since(began))
			classes := make([]string, 0, len(s.faults))
			for class := range s.faults {
				classes = append(classes, class)
			}
			slices.SortFunc(classes, func(a, b string) int {
				return cmp.Or(cmp.Compare(len(s.faults[a].order), len(s.faults[b].order)), cmp.Compare(a, b))
			})
			for _, class := range classes {
				fault := s.faults[class]
				t.Errorf("%d orders: %s\n\t%s", fault.seen, fault.wrong, strings.Join(fault.order, "\n\t"))
			}
		})
	}
}
