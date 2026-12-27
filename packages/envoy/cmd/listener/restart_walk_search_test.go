package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	case "at", "lookedAt", "noneAt", "listedAt":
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
	walkTime  = reflect.TypeFor[time.Time]()
	walkRun   = reflect.TypeFor[*relayRun]()
	walkMutex = reflect.TypeFor[sync.Mutex]()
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
		if v.Type() == walkMutex {
			return
		}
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
	memory   *relayMemory
	called   bool
	record   *relayRecord
	creating *consumerCreate
}

func (w *walk) state() (state walkState, marks, revisions []uint64) {
	looks := &w.p.relays.looks
	state = walkState{run: w.run, current: w.current, recorded: w.recorded, open: w.open, pending: w.pending, adrift: w.adrift, undead: w.undead,
		entry: w.entry, unheard: w.unheard, bound: w.bound, revision: w.revision, listed: w.listed, listedAt: w.listedAt, slow: w.slow,
		passing: w.passing, oracle: *w.o, seen: looks.seen[walkSessionID], memory: looks.memories[walkSessionID], called: w.listed != nil && !w.p.listIsTrue(), creating: w.p.slow}
	if w.p.run != nil {
		state.record = w.p.run.relay
	}
	if w.listed != nil {
		marks = append(marks, w.listedAt)
	}
	if w.passing != nil && !w.passing.looked {
		marks = append(marks, w.passing.at)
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

type walkFault struct {
	order []string
	wrong string
	seen  int
}

// walkSearch is the set of states that the orders of one naming mode reach.
type walkSearch struct {
	mode walkMode

	mu      sync.Mutex
	states  map[walkStateKey]struct{}
	played  int
	capped  int
	longest int
	faults  map[string]*walkFault
	traces  map[string]struct{}
}

var walkNumbers = regexp.MustCompile(`[0-9]+|relay:\S+`)

// fails keeps the shortest order of each kind of fault.
func (s *walkSearch) fails(order *walkOrder, last string, wrong []string) {
	names := make([]string, 0, order.length+1)
	for _, event := range order.events() {
		names = append(names, event.name)
	}
	names = append(names, last)
	class := walkNumbers.ReplaceAllString(wrong[0], "n")
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.faults[class]
	if held == nil {
		held = &walkFault{}
		s.faults[class] = held
	}
	if held.seen++; held.order == nil || cmp.Or(cmp.Compare(len(names), len(held.order)), slices.Compare(names, held.order)) < 0 {
		held.order, held.wrong = names, strings.Join(wrong, "; ")
	}
}

func (s *walkSearch) isNew(key walkStateKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.states[key]; seen {
		return false
	}
	s.states[key] = struct{}{}
	return true
}

// goesOn plays each event of one kind, a choice or not, that can follow an order, and returns the
// orders that reach a new state. An order that went wrong ends there. Each new state is also ended
// in each way that makes the listener forget the session.
func (s *walkSearch) goesOn(order *walkOrder, choices bool) (next []*walkOrder) {
	played, capped, traces := 0, 0, map[string]struct{}{}
	for _, event := range replayWalk(s.mode, order).events() {
		if event.choice != choices {
			continue
		}
		w := replayWalk(s.mode, order)
		w.p.relays.looks.onLook = func(look consumerLook) { traces[lookTrace(look)] = struct{}{} }
		played++
		if wrong := w.plays(event); len(wrong) > 0 {
			s.fails(order, event.name, wrong)
			continue
		}
		if !w.within() {
			capped++
			continue
		}
		if !s.isNew(w.key()) {
			continue
		}
		longer := order.then(event)
		next = append(next, longer)
		for i, closing := range closings {
			if i > 0 {
				w = replayWalk(s.mode, longer)
			}
			if wrong := w.closes(closing.end, closing.then); len(wrong) > 0 {
				s.fails(longer, closing.name, wrong)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.traces, traces)
	s.played, s.capped, s.longest = s.played+played, s.capped+capped, max(s.longest, order.length)
	return next
}

// all goes on from every order, on every processor.
func (s *walkSearch) all(orders []*walkOrder, choices bool) []*walkOrder {
	next := make([][]*walkOrder, len(orders))
	var at atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for i := at.Add(1) - 1; i < int64(len(orders)); i = at.Add(1) - 1 {
				next[i] = s.goesOn(orders[i], choices)
			}
		})
	}
	workers.Wait()
	return slices.Concat(next...)
}

// searchWalk plays every order that holds at most this many choices. It takes the states with fewer
// choices first, so it goes on from each state once, with as many choices left as any order leaves.
func searchWalk(mode walkMode, choices int) *walkSearch {
	s := &walkSearch{mode: mode, states: map[walkStateKey]struct{}{newWalk(mode).key(): {}}, faults: map[string]*walkFault{}, traces: map[string]struct{}{}}
	for level, spent := []*walkOrder{{}}, 0; ; spent++ {
		for next := level; len(next) > 0; level = append(level, next...) {
			next = s.all(next, false)
		}
		if spent == choices {
			return s
		}
		level = s.all(level, true)
	}
}

func walkRestarts(t *testing.T, mode walkMode) {
	choices := walkChoices
	if text := os.Getenv("WALK_DEPTH"); text != "" {
		choices, _ = strconv.Atoi(text)
	}
	s := searchWalk(mode, choices)
	t.Logf("%d states, %d events played, %d orders past the caps, at most %d choices and %d events in an order", len(s.states), s.played, s.capped, choices, s.longest)
	for _, class := range slices.SortedFunc(maps.Keys(s.faults), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(s.faults[a].order), len(s.faults[b].order)), cmp.Compare(a, b))
	}) {
		fault := s.faults[class]
		t.Errorf("%d orders: %s\n\t%s", fault.seen, fault.wrong, strings.Join(fault.order, "\n\t"))
	}
}

func TestTheRestartCountInEveryShortOrderWithFixedNames(t *testing.T) { walkRestarts(t, walkFixed) }

func TestTheRestartCountInEveryShortOrderWithFreshNames(t *testing.T) { walkRestarts(t, walkFresh) }
