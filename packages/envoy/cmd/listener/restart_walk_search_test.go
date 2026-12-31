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

	"github.com/sjawhar/envoy/internal/bus"
)

type walkStateKey [16]byte

type walkShape struct {
	text      []byte
	sequences []uint64
	at        []int
	names     map[any]int
	marks     []uint64
	orders    []uint64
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
	case "order", "seen":
		s.place(number, s.orders)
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
	walkTime    = reflect.TypeFor[time.Time]()
	walkRunType = reflect.TypeFor[*relayRun]()
	walkMutex   = reflect.TypeFor[sync.Mutex]()
)

func (s *walkShape) add(field string, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			s.text = append(s.text, '-')
			return
		}
		if v.Type() == walkRunType {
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

type walkState struct {
	runs     []*walkRun
	records  []*relayRecord
	live     *walkRun
	current  *walkConsumer
	recorded string
	open     *walkOperation
	pending  bool
	gaps     bool
	adrift   []*walkCreate
	undead   *walkConsumer
	entry    walkEntry
	unheard  []walkChange
	bound    bool
	loses    bool
	gains    bool
	listed   *walkConsumer
	listedAt uint64
	slow     *walkCreate
	slowSent *bus.SentCreate
	landing  bool
	oracle   walkOracle
	seen     *consumerSeen
	relay    *relayLooks
	called   bool
}

func (w *walk) state() (state walkState, marks, orders []uint64) {
	looks := &w.p.relays.looks
	state = walkState{runs: w.runs, live: w.live, current: w.current, recorded: w.recorded, open: w.open, pending: w.pending, gaps: w.gaps, adrift: w.adrift, undead: w.undead,
		entry: w.entry, unheard: w.unheard, bound: w.bound, loses: w.loses, gains: w.gains, listed: w.listed, listedAt: w.listedAt, slow: w.slow, slowSent: w.p.sent[w.slow],
		landing: w.landing, oracle: *w.o, seen: looks.seen[walkSessionID], relay: looks.latest[walkSessionID], called: w.listed != nil && w.p.called()}
	for _, run := range w.runs {
		state.records = append(state.records, run.run.relay)
		if run.passing != nil && !run.passing.looked {
			marks = append(marks, run.passing.at)
		}
	}
	if w.listed != nil {
		marks = append(marks, w.listedAt)
	}
	for _, change := range w.unheard {
		orders = append(orders, change.order)
	}
	return state, marks, orders
}

func (w *walk) key() (key walkStateKey) {
	state, marks, orders := w.state()
	s := &walkShape{names: map[any]int{}, text: make([]byte, 0, 2048), marks: marks, orders: orders}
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

type walkOrder struct {
	before *walkOrder
	event  walkEvent
	length int
	state  walkStateKey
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
	w, _ := newWalk(mode)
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

type walkSearch struct {
	mode walkMode

	mu      sync.Mutex
	states  map[walkStateKey]*walkOrder
	again   []walkMeeting
	played  int
	longest int
	faults  map[string]*walkFault
	traces  map[string]struct{}
}

type walkMeeting struct{ first, order *walkOrder }

var walkNumbers = regexp.MustCompile(`[0-9]+|relay:\S+`)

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

func (s *walkSearch) isNew(key walkStateKey, order *walkOrder) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if first := s.states[key]; first != nil {
		s.again = append(s.again, walkMeeting{first: first, order: order})
		return false
	}
	s.states[key] = order
	return true
}

func (s *walkSearch) goesOn(order *walkOrder, choices bool) (next []*walkOrder) {
	played, traces := 0, map[string]struct{}{}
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
		longer := order.then(event)
		longer.state = w.key()
		if !s.isNew(longer.state, longer) {
			continue
		}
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
	s.played, s.longest = s.played+played, max(s.longest, order.length)
	return next
}

func (s *walkSearch) each(count int, do func(i int)) {
	var at atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for i := int(at.Add(1)) - 1; i < count; i = int(at.Add(1)) - 1 {
				do(i)
			}
		})
	}
	workers.Wait()
}

func (s *walkSearch) all(orders []*walkOrder, choices bool) []*walkOrder {
	next := make([][]*walkOrder, len(orders))
	s.each(len(orders), func(i int) { next[i] = s.goesOn(orders[i], choices) })
	return slices.Concat(next...)
}

func searchWalk(mode walkMode, choices, place, parts int) *walkSearch {
	first, wrong := newWalk(mode)
	s := &walkSearch{mode: mode, states: map[walkStateKey]*walkOrder{first.key(): {}}, faults: map[string]*walkFault{}, traces: map[string]struct{}{}}
	if len(wrong) > 0 {
		s.fails(&walkOrder{}, "the relay's first pass", wrong)
		return s
	}
	for level, spent := []*walkOrder{{}}, 0; ; spent++ {
		for next := level; len(next) > 0; level = append(level, next...) {
			next = s.all(next, false)
		}
		if spent == choices {
			return s
		}
		if spent == choices-1 {
			level = slices.DeleteFunc(level, func(order *walkOrder) bool { return int(order.state[0])%parts != place })
		}
		level = s.all(level, true)
	}
}

func (s *walkSearch) goesOnFrom(order *walkOrder) (ways []string) {
	for _, event := range replayWalk(s.mode, order).events() {
		w := replayWalk(s.mode, order)
		wrong := w.plays(event)
		ways = append(ways, fmt.Sprintf("%s: %x %v", event.name, w.key(), wrong))
	}
	return ways
}

func (o *walkOrder) names() string {
	var names []string
	for _, event := range o.events() {
		names = append(names, event.name)
	}
	return strings.Join(names, "; ")
}

func (s *walkSearch) reports(t *testing.T) {
	t.Helper()
	for _, class := range slices.SortedFunc(maps.Keys(s.faults), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(s.faults[a].order), len(s.faults[b].order)), cmp.Compare(a, b))
	}) {
		fault := s.faults[class]
		t.Errorf("%d orders: %s\n\t%s", fault.seen, fault.wrong, strings.Join(fault.order, "\n\t"))
	}
}

func walksAlike(t *testing.T, mode walkMode) {
	s := searchWalk(mode, walkAlikeChoices, 0, 1)
	s.reports(t)
	t.Logf("%d states, met again by %d orders", len(s.states), len(s.again))
	if len(s.again) < walkAlikeOrders {
		t.Fatalf("%d orders met a state again, want at least %d", len(s.again), walkAlikeOrders)
	}
	s.each(len(s.again), func(i int) {
		first, order := s.again[i].first, s.again[i].order
		if want, got := s.goesOnFrom(first), s.goesOnFrom(order); !slices.Equal(want, got) {
			at := 0
			for at < min(len(want), len(got))-1 && want[at] == got[at] {
				at++
			}
			t.Errorf("one state goes on in two ways:\n\t%s\n\t%s\n\t%s\n\t%s", first.names(), order.names(), want[at], got[at])
		}
	})
}

func TestTheWalksStatesWithFixedNamesGoOnAlike(t *testing.T) { walksAlike(t, walkFixed) }

func TestTheWalksStatesWithFreshNamesGoOnAlike(t *testing.T) { walksAlike(t, walkFresh) }

func walkRestarts(t *testing.T, mode walkMode, place int) {
	choices := walkChoices
	if text := os.Getenv("WALK_DEPTH"); text != "" {
		var err error
		if choices, err = strconv.Atoi(text); err != nil || choices < 0 {
			t.Fatalf("WALK_DEPTH is %q, want a number of choices", text)
		}
	}
	floors := walkFloors[mode]
	s := searchWalk(mode, choices, place, len(floors))
	switch floor := floors[place]; {
	case choices < walkChoices:
		t.Logf("%d choices are fewer than the test's %d, so no floor holds the number of states", choices, walkChoices)
	case len(s.states) < floor:
		t.Errorf("the walk reached %d states, want at least %d", len(s.states), floor)
	}
	t.Logf("%d states, %d events played, at most %d choices and %d events in an order", len(s.states), s.played, choices, s.longest)
	s.reports(t)
}

func TestTheRestartCountInEveryShortOrderWithFixedNames(t *testing.T) {
	walkRestarts(t, walkFixed, 0)
}

func TestTheRestartCountInEveryShortOrderWithFreshNames(t *testing.T) { walkRestarts(t, walkFresh, 0) }

// Each half plays the last choice from the states whose key falls to it: two processes list the same
// states in different orders, so a place in the list would leave some to neither.
func TestTheRestartCountInEveryShortOrderWithFreshNamesPartTwo(t *testing.T) {
	walkRestarts(t, walkFresh, 1)
}
