package supervise

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type outsideStood string

const (
	stoodInTaskTurn     outsideStood = "in a turn of its confirmed task"
	stoodOwingTask      outsideStood = "ready holding its task published and not taken"
	stoodInMessageTurn  outsideStood = "in a message's turn"
	stoodHoldingNothing outsideStood = "holding nothing"
)

type takeBackWrite string

const (
	takeBackNone          takeBackWrite = "none"
	takeBackTaken         takeBackWrite = "taken"
	takeBackRefused       takeBackWrite = "refused"
	takeBackUnknownLanded takeBackWrite = "unknown, landed"
	takeBackUnknownLost   takeBackWrite = "unknown, not landed"
)

func (w takeBackWrite) failed() bool {
	return w == takeBackRefused || w == takeBackUnknownLanded || w == takeBackUnknownLost
}

type nextEvent string

const (
	atReplay                nextEvent = "the boot's replay"
	atReplayAtPlace         nextEvent = "the boot's replay at the place its pass took"
	atReportOutside         nextEvent = "the report read again as outside"
	atReportNeither         nextEvent = "the report read neither way"
	atReportRefused         nextEvent = "the report read neither way, its relaunch refused"
	atReportTakeBackRefused nextEvent = "the report read neither way, its take-back refused"
	atReportOutsideRefused  nextEvent = "a minute on, the report read as outside, its relaunch refused"
	atReportOutsideQueued   nextEvent = "the report read as outside, behind another claim's wake"
)

type outsideCell struct {
	recordStored   bool
	takeBack       takeBackWrite
	decisionStored bool
	restart        bool
	replayFirst    bool
	outside        bool
}

// cannotHappen is the rule of the table that says the cell cannot happen, the first of the six
func (c outsideCell) cannotHappen() string {
	switch {
	case c.decisionStored && !c.recordStored:
		return "I1"
	case c.decisionStored && c.takeBack.failed():
		return "I2"
	case c.replayFirst && !c.restart:
		return "I3"
	case c.replayFirst && !c.decisionStored:
		return "I4"
	case c.recordStored && c.takeBack == takeBackNone && !c.decisionStored:
		return "I5"
	case c.recordStored && c.takeBack == takeBackTaken && !c.decisionStored:
		// I6: the take-back writes the delivery alone, since the agent's take of the task stands
		// for the handshake (interrupted), so the record reaches the store only in the decision's
		// own write, with the decision.
		return "I6"
	}
	return ""
}

func (c outsideCell) String() string {
	stored := map[bool]string{true: "stored", false: "not stored"}
	restart, first, reading := "no restart", "first -", "read outside"
	if c.restart {
		restart, first = "restart", "report first"
		if c.replayFirst {
			first = "replay first"
		}
	}
	if !c.outside {
		reading = "read neither way"
	}
	return fmt.Sprintf("record %s, take-back %s, decision %s, %s, %s, %s",
		stored[c.recordStored], c.takeBack, stored[c.decisionStored], restart, first, reading)
}

func (c outsideCell) order(n int) outsideOrder {
	o := outsideOrder{name: fmt.Sprintf("row %d: %s", n, c), stood: stoodInTaskTurn,
		recordStored: c.recordStored, takeBack: c.takeBack, decisionStored: c.decisionStored,
		restart: c.restart, told: endFromOutside}
	if c.takeBack == takeBackNone {
		o.stood, o.told = stoodOwingTask, ""
	}
	report := atReportOutside
	if !c.outside {
		report = atReportNeither
	}
	switch {
	case c.replayFirst:
		o.at = []nextEvent{atReplay, report}
	case c.restart && c.decisionStored:
		o.at = []nextEvent{report, atReplay}
	default:
		o.at = []nextEvent{report}
	}
	if c.restart && !c.recordStored && !c.outside {
		o.death = true
		if o.stood != stoodOwingTask {
			o.told = "the process died"
		}
	}
	return o
}

// possibleOrders is the table's rows that can happen, in its order and under its numbers: the
// product of the six dimensions, 160 cells, less the 112 that the table's five rules say cannot
// happen, less the four more that I6 rules out. The table numbers the 48 cells its five rules
// leave, so I6 takes four numbered rows, 13 to 16, and every other row keeps the number the table
// gives it. It fails the test unless each rule takes the number of cells counted for it.
func possibleOrders(t *testing.T) []outsideOrder {
	t.Helper()
	var orders []outsideOrder
	ruled := map[string]int{}
	numbered := 0
	takeBacks := []takeBackWrite{takeBackNone, takeBackTaken, takeBackRefused, takeBackUnknownLanded, takeBackUnknownLost}
	for _, recordStored := range []bool{true, false} {
		for _, takeBack := range takeBacks {
			for _, decisionStored := range []bool{true, false} {
				for _, restart := range []bool{false, true} {
					for _, replayFirst := range []bool{false, true} {
						for _, outside := range []bool{true, false} {
							c := outsideCell{recordStored, takeBack, decisionStored, restart, replayFirst, outside}
							rule := c.cannotHappen()
							if rule != "" && rule != "I6" {
								ruled[rule]++
								continue
							}
							numbered++
							if rule != "" {
								ruled[rule]++
								continue
							}
							orders = append(orders, c.order(numbered))
						}
					}
				}
			}
		}
	}
	want := map[string]int{"I1": 40, "I2": 24, "I3": 24, "I4": 20, "I5": 4, "I6": 4}
	if !maps.Equal(ruled, want) || numbered != 48 || len(orders) != 44 {
		t.Fatalf("the product leaves %d numbered cells and %d that can happen, its rules taking %v; want the table's 48 and 44 of them, the rules taking %v",
			numbered, len(orders), ruled, want)
	}
	return orders
}

func besideTheProduct() []outsideOrder {
	decided := func(o outsideOrder) outsideOrder {
		o.recordStored, o.decisionStored, o.restart = true, true, true
		return o
	}
	return []outsideOrder{
		decided(outsideOrder{
			name:  "beside the product: holding nothing, the decision stored, restart, the report read neither way, then the replay",
			stood: stoodHoldingNothing, takeBack: takeBackNone, at: []nextEvent{atReportNeither, atReplay},
		}),
		decided(outsideOrder{
			name:  "beside the product: in a message's turn, the decision stored, restart, the report read neither way, then the replay",
			stood: stoodInMessageTurn, takeBack: takeBackNone, at: []nextEvent{atReportNeither, atReplay}, told: endFromOutside,
		}),
		decided(outsideOrder{
			name:  "beside the product: the relaunch refused at D1 and at D2, then the report read neither way",
			stood: stoodInTaskTurn, takeBack: takeBackTaken, refused: true,
			at: []nextEvent{atReportRefused, atReportNeither}, told: endFromOutside,
		}),
		decided(outsideOrder{
			name:  "beside the product: the earlier daemon's cause, restart, the replay alone",
			stood: stoodInTaskTurn, takeBack: takeBackTaken, cause: earlierOutsideWords,
			at: []nextEvent{atReplay}, told: earlierOutsideWords,
		}),
		decided(outsideOrder{
			name:  "beside the product: the earlier daemon's cause, restart, the report read neither way, then the replay",
			stood: stoodInTaskTurn, takeBack: takeBackTaken, cause: earlierOutsideWords,
			at: []nextEvent{atReportNeither, atReplay}, told: earlierOutsideWords,
		}),
		{
			name:  "beside the product: the take-back refused, restart, the replay at its place over no decision, then the report read outside",
			stood: stoodInTaskTurn, takeBack: takeBackRefused, restart: true,
			at: []nextEvent{atReplayAtPlace, atReportOutside}, told: endFromOutside,
		},
		{
			name:  "beside the product: the take-back of unknown outcome not landed, restart, the replay at its place over no decision, then the report read outside",
			stood: stoodInTaskTurn, takeBack: takeBackUnknownLost, restart: true,
			at: []nextEvent{atReplayAtPlace, atReportOutside}, told: endFromOutside,
		},
		{
			name:  "beside the product: the first report read neither way, its take-back refused, then the report read as outside, its relaunch refused, then the report read as outside behind another claim's wake",
			stood: stoodInTaskTurn, firstNeither: true, takeBack: takeBackRefused,
			at:    []nextEvent{atReportOutsideRefused, atReportOutsideQueued},
			death: true, told: "the process died",
		},
		{
			name:  "beside the product: the first report read neither way, its relaunch refused, then the report read as outside three times a minute apart, its relaunch refused",
			stood: stoodInTaskTurn, firstNeither: true, takeBack: takeBackTaken, decisionStored: true, refused: true,
			at:    []nextEvent{atReportOutsideRefused, atReportOutsideRefused, atReportOutsideRefused, atReportOutsideQueued},
			death: true, told: "the process died",
		},
		{
			name:  "beside the product: holding nothing, the first report read neither way, restart, the report read as outside, then the replay at the place the boot's pass took",
			stood: stoodHoldingNothing, firstNeither: true, takeBack: takeBackNone, decisionStored: true, restart: true,
			at: []nextEvent{atReportOutside, atReplayAtPlace}, death: true,
		},
		{
			name:  "beside the product: displaced first, its relaunch refused, restart, the report read as outside, its relaunch refused, then the report read as outside behind another claim's wake",
			stood: stoodInTaskTurn, displacedFirst: true, takeBack: takeBackTaken, refused: true, restart: true,
			at: []nextEvent{atReportOutsideRefused, atReportOutsideQueued}, told: endDisplaced,
		},
		{
			name:  "beside the product: displaced first, its take-back refused, restart, the report read neither way, its take-back refused, then the report read neither way",
			stood: stoodInTaskTurn, displacedFirst: true, takeBack: takeBackRefused, restart: true,
			at: []nextEvent{atReportTakeBackRefused, atReportNeither}, told: endDisplaced,
		},
		{
			name:  "beside the product: displaced first, its take-back refused, restart, then the report read neither way",
			stood: stoodInTaskTurn, displacedFirst: true, takeBack: takeBackRefused, restart: true,
			at: []nextEvent{atReportNeither}, told: endDisplaced,
		},
		{
			name:  "beside the product: displaced first, its relaunch refused, restart, then the report read neither way",
			stood: stoodInTaskTurn, displacedFirst: true, takeBack: takeBackTaken, refused: true, restart: true,
			at: []nextEvent{atReportNeither}, told: endDisplaced,
		},
		{
			name:  "beside the product: holding nothing, displaced first, its relaunch refused, restart, then the report read neither way",
			stood: stoodHoldingNothing, displacedFirst: true, takeBack: takeBackNone, refused: true, restart: true,
			at: []nextEvent{atReportNeither},
		},
	}
}

type outsideOrder struct {
	name           string
	stood          outsideStood
	recordStored   bool
	takeBack       takeBackWrite
	decisionStored bool
	refused        bool
	firstNeither   bool
	displacedFirst bool
	cause          string
	restart        bool
	at             []nextEvent
	death          bool
	told           string
}

const earlierOutsideWords = "something outside its pod ended that pod"

var errStoreRefused = errors.New("the store refused the write")

type unknownOutcomeStore struct {
	*memStore
	landed bool
}

var errOutcomeUnknown = errors.New("the commit's answer was lost")

func (s *unknownOutcomeStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	if s.landed {
		if err := s.memStore.PutDelivery(ctx, token, d); err != nil {
			return err
		}
	}
	return errOutcomeUnknown
}

func (s *unknownOutcomeStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	if s.landed {
		if err := s.memStore.PutClaimAndDelivery(ctx, c, d); err != nil {
			return err
		}
	}
	return errOutcomeUnknown
}

func (s *unknownOutcomeStore) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	if s.landed {
		if err := s.memStore.MarkDeliveryRan(ctx, token, deliveryID); err != nil {
			return err
		}
	}
	return errOutcomeUnknown
}

// the 44 cells of the product of its six dimensions that can happen, named by the table's row
// failed. It holds D1's store to the row before the next event, and then runs the row's events,
// at D1 or across a restart.
// read neither way over a record with no decision goes to died (rows 18, 20, 22, 24, 26, 28, 38,
// 42 and 46 charge a death); endedFromOutside deciding again at every report, so D2's
func TestAnEndFromOutsideMetAgainIsContinuedUnchargedInEveryPossibleOrder(t *testing.T) {
	t.Parallel()
	for _, o := range append(possibleOrders(t), besideTheProduct()...) {
		t.Run(o.name, o.walk)
	}
}

func (o outsideOrder) walk(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	task := o.stand(h)
	queueAhead(h, 1)
	ended, read := h.locator(), h.generation()

	o.breakD1(h)
	end := runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}
	switch {
	case o.firstNeither:
		end.Kind, end.EndReading = runtime.NotRecordedProcess, ""
	case o.displacedFirst:
		end.EndReading, end.Displaced = "", true
	}
	err := h.handle(RuntimeObservation{Observation: end})
	if want := o.d1Fails(); (err != nil) != want {
		t.Fatalf("the end at D1 answered %v, want an error %v", err, want)
	}
	if !o.takeBack.failed() && !o.refused {
		h.wantWaitingWake(WakeLaunch)
	}
	raised := !o.takeBack.failed() && !o.refused
	answerEveryWrite(h)
	if o.displacedFirst || o.recordStored && o.takeBack.failed() {
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Uncertain, At: h.clock.Now()}})
	}
	if o.firstNeither && !o.takeBack.failed() {
		o.wantCharged(h, "the end at D1", raised)
	} else {
		h.wantNothingCharged("the end at D1")
	}
	o.wantStoredAtD1(h, task, read)
	if o.cause != "" {
		c := h.store.load(h.token)
		c.EndedWork.Cause = o.cause
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatalf("write the earlier daemon's record: %v", err)
		}
	}

	var turnEnd turnEndWatch
	want := func(when string, wrong ...string) {
		t.Helper()
		if got := cmp.Or(wrong...); got != "" {
			t.Fatalf("%s: %s", when, got)
		}
	}
	want("the end at D1", turnEnd.see(h), outsideEndQueued(h), o.deathStands(h, read), deathUnjudged(h, ended))
	h.advance(time.Second)
	sent := len(h.prompts())
	var boot *wakepace.Place
	if o.restart {
		h.restart()
		firstAhead(h.deps.WakePace.Pacer, 1)
		if slices.Contains(o.at, atReplayAtPlace) {
			boot = h.deps.WakePace.Pacer.Join(wakepace.First)
		}
		turnEnd.restarted(h)
		raised = false
		want("the restart", turnEnd.see(h), o.deathStands(h, read), deathUnjudged(h, ended))
	}
	for _, ev := range o.at {
		o.reach(h, ev, ended, read, boot)
		raised = raised || !slices.Contains([]nextEvent{atReportRefused, atReportOutsideRefused, atReportTakeBackRefused}, ev)
		want(string(ev), notHeld(h, task), outsideEndQueued(h), o.deathStands(h, read), deathUnjudged(h, ended))
		o.wantCharged(h, string(ev), raised)
		want(string(ev), turnEnd.see(h))
	}
	o.wantRecord(h, read, "the events after the end")

	charged := h.budgets()
	h.advance(time.Second)
	o.reach(h, atReportNeither, ended, read, nil)
	if got := h.budgets(); got != charged {
		t.Fatalf("a repeated report left budgets %+v, want %+v: it charges nothing new", got, charged)
	}
	if decides := !o.displacedFirst || o.readsOutside(); turnEnd.claim.decided != decides {
		t.Fatalf("a repeated report: the claim reads deathCharged=%v, want the end decided %v", h.claim().DeathCharged, decides)
	}
	want("a repeated report", turnEnd.see(h), notHeld(h, task), outsideEndQueued(h), o.deathStands(h, read), deathUnjudged(h, ended))

	h.wantWaitingWake(WakeLaunch)
	h.advanceToTurn(h.m)
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("resumed %+v from %+v, want the claim's own recorded session after the ended incarnation",
			resume.Spec, resume.Previous)
	}
	o.wantCharged(h, "the relaunch", raised)
	want("the relaunch", notHeld(h, task), turnEnd.see(h))
	o.wantRecord(h, read, "the relaunch")

	h.relaunched()
	if o.death {
		h.wantBudgets(Budgets{Deaths: o.deaths()})
	} else {
		h.wantNothingCharged("the relaunch's ready")
	}
	want("the relaunch's ready", notHeld(h, task), turnEnd.see(h))
	o.wantTold(h, sent, task)
}

func (o outsideOrder) stand(h *harness) string {
	h.t.Helper()
	switch o.stood {
	case stoodInTaskTurn:
		h.reach(StateWorking)
		if p := h.pending(); p.Task != owedTask || p.ConfirmedAt.IsZero() {
			h.t.Fatalf("pending %+v, want the task %q taken by the turn the end cuts off", p, owedTask)
		}
		return owedTask
	case stoodOwingTask:
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: owedTask})
		h.wantOwed(owedTask)
		return owedTask
	case stoodInMessageTurn:
		h.reach(StateIdle)
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: h.token})
		h.advance(time.Minute)
		return ""
	}
	h.reach(StateReady)
	return ""
}

func (o outsideOrder) breakD1(h *harness) {
	switch o.takeBack {
	case takeBackRefused:
		h.store.fail("PutDelivery", errStoreRefused)
	case takeBackUnknownLanded, takeBackUnknownLost:
		h.m.deps.Store = &unknownOutcomeStore{memStore: h.store, landed: o.takeBack == takeBackUnknownLanded}
	}
	if !o.decisionStored && !o.takeBack.failed() && !o.displacedFirst {
		h.store.fail("PutClaim", errStoreRefused)
	}
	if o.refused {
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	}
}

func (o outsideOrder) d1Fails() bool {
	return o.takeBack.failed() || !o.decisionStored || o.refused
}

func (o outsideOrder) wantStoredAtD1(h *harness, task string, read uint64) {
	h.t.Helper()
	stored := h.store.load(h.token)
	recorded := stored.EndedWork.FromOutside && stored.EndedWork.Generation == read
	if recorded != o.recordStored || stored.DeathCharged != o.decisionStored {
		h.t.Fatalf("D1's store holds the record %+v and deathCharged=%v, want the record of the end stored %v and the decision stored %v",
			stored.EndedWork, stored.DeathCharged, o.recordStored, o.decisionStored)
	}
	if got := stored.EndedWork; o.displacedFirst && (got.Cause != endDisplaced || !got.Displaced || got.Generation != read) {
		h.t.Fatalf("D1's store holds the record %+v, want displaced's record of the ended launch %d", got, read)
	}
	if task == "" {
		return
	}
	if stored.Pending == nil || stored.Pending.Task != task {
		h.t.Fatalf("D1's store holds the task %+v, want %q", stored.Pending, task)
	}
	confirmed := !stored.Pending.ConfirmedAt.IsZero()
	if want := o.takeBack == takeBackRefused || o.takeBack == takeBackUnknownLost; confirmed != want {
		h.t.Fatalf("D1's store holds the task confirmed %v, want %v: the take-back %s", confirmed, want, o.takeBack)
	}
}

func (o outsideOrder) reach(h *harness, ev nextEvent, ended runtime.Locator, read uint64, boot *wakepace.Place) {
	h.t.Helper()
	if ev == atReportOutsideRefused {
		h.advance(time.Minute)
	}
	outside := runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}
	neither := runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}
	switch ev {
	case atReplay:
		h.must(RecordedDeath{Claim: h.token, Generation: read})
	case atReplayAtPlace:
		h.must(RecordedDeath{Claim: h.token, Generation: read, Place: boot})
	case atReportOutside:
		h.must(RuntimeObservation{Observation: outside})
	case atReportOutsideQueued:
		next := waveToken(1)
		h.mustPostTo(h.machineFor(wakeClaim(next, StateQueued)), RequestSpawn{Claim: next})
		h.must(RuntimeObservation{Observation: outside})
	case atReportNeither:
		h.must(RuntimeObservation{Observation: neither})
	case atReportRefused, atReportOutsideRefused:
		report := neither
		if ev == atReportOutsideRefused {
			report = outside
		}
		store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.m.deps.Store = store
		if err := h.handle(RuntimeObservation{Observation: report}); err == nil {
			h.t.Fatal("the relaunch the report raised was taken, want the lifecycle recheck's refusal of it")
		}
		store.failing = false
	case atReportTakeBackRefused:
		h.store.fail("PutDelivery", errStoreRefused)
		if err := h.handle(RuntimeObservation{Observation: neither}); err == nil {
			h.t.Fatal("the take-back the report made was written, want the store's refusal of it")
		}
		h.store.fail("PutDelivery", nil)
	}
}

func (o outsideOrder) readsOutside() bool {
	return slices.ContainsFunc(o.at, func(ev nextEvent) bool {
		return ev == atReportOutside || ev == atReportOutsideRefused || ev == atReportOutsideQueued
	})
}

type turnEndWatch struct{ claim, stored turnEndSide }

type turnEndSide struct {
	decided bool
	at      time.Time
}

func (w *turnEndWatch) see(h *harness) string {
	return cmp.Or(w.claim.see("the claim's", h.claim()), w.stored.see("the stored claim's", h.store.load(h.token)))
}

func (s *turnEndSide) see(whose string, c Claim) string {
	switch {
	case s.decided && !c.LastTurnEnd.Equal(s.at):
		return fmt.Sprintf("%s lastTurnEnd moved to %s, want %s, where the decision of the end put it",
			whose, c.LastTurnEnd, s.at)
	case !s.decided && c.DeathCharged:
		s.decided, s.at = true, c.LastTurnEnd
	}
	return ""
}

func (w *turnEndWatch) restarted(h *harness) {
	if !h.claim().DeathCharged {
		w.claim = turnEndSide{}
	}
}

func notHeld(h *harness, task string) string {
	if task == "" {
		return ""
	}
	if p := h.claim().Pending; p == nil || p.Task != task {
		return fmt.Sprintf("the claim holds %+v, want its task %q still held", p, task)
	}
	if stored, held := h.store.delivery(h.token); !held || stored.Task != task {
		return fmt.Sprintf("the store holds %+v (held %v), want the task %q still held", stored, held, task)
	}
	return ""
}

func outsideEndQueued(h *harness) string {
	v := h.m.view.Load()
	if v.place == nil || !v.Claim.decidedFromOutside() || v.place.Queue() == wakepace.Second {
		return ""
	}
	return "the claim holds its end decided from outside the pod and its paced wake waits in the pacing's first queue, want the second: such an end charges no death"
}

func deathRetyped(h *harness, generation uint64) string {
	v := h.m.view.Load()
	switch c := v.Claim; {
	case c.Generation != generation || c.Locator == nil:
	case !c.judgedDeath() || c.recordedFromOutside():
		return fmt.Sprintf("the claim reads deathCharged=%v over the record %+v, want the death died judged first to stay that death, its end never typed as one from outside the pod",
			c.DeathCharged, c.EndedWork)
	case v.place != nil && v.place.Queue() != wakepace.First:
		return "the claim holds the death died judged first and its paced wake waits in the pacing's second queue, want the first, where a charged death's waits"
	}
	return ""
}

func (o outsideOrder) deathStands(h *harness, read uint64) string {
	switch {
	case o.displacedFirst:
		return displacementRejudged(h, read, 0)
	case !o.firstNeither:
		return ""
	}
	if n := continuedLines(h); n != 0 {
		return fmt.Sprintf("the claim logged %d lines of an end from outside its pod continued charged nothing, want none over the death died judged first", n)
	}
	return deathRetyped(h, read)
}

func deathUnjudged(h *harness, ended runtime.Locator) string {
	c := h.claim()
	if !c.chargedDeath() || c.Locator == nil || *c.Locator != ended {
		return ""
	}
	if len(h.logs.lines(diedLine, "claim="+string(h.token))) != 0 {
		return ""
	}
	return fmt.Sprintf("the claim reads a charged death over the record %+v and died never judged its process, want an end decided from outside the pod read as one",
		c.EndedWork)
}

const diedLine = "supervise: process died"

func continuedLines(h *harness) int {
	return len(h.logs.lines(continuedFromOutsideLine, "claim="+string(h.token)))
}

func answerEveryWrite(h *harness) {
	h.store.fail("PutDelivery", nil)
	h.store.fail("PutClaim", nil)
	h.m.deps.Store = h.store
}

func (o outsideOrder) wantCharged(h *harness, when string, raised bool) {
	h.t.Helper()
	if !o.death {
		h.wantNothingCharged(when)
		return
	}
	want := Budgets{Deaths: o.deaths()}
	if raised {
		want.LaunchFailures = 1
	}
	if got := h.budgets(); got != want {
		h.t.Fatalf("%s: budgets %+v, want %+v: the row's deaths, and the launch failure where the death's relaunch charged it",
			when, got, want)
	}
}

func (o outsideOrder) deaths() int {
	if !o.death || o.stood == stoodHoldingNothing {
		return 0
	}
	return 1
}

func (o outsideOrder) wantRecord(h *harness, read uint64, when string) {
	h.t.Helper()
	got := h.claim().EndedWork
	if o.death && o.told == "" {
		if got.Tells() {
			h.t.Fatalf("%s: the claim records %+v, want nothing told of a death that cut off no work", when, got)
		}
		return
	}
	if got.Generation != read {
		h.t.Fatalf("%s: the claim records %+v, want the record of the ended launch %d", when, got, read)
	}
	if o.death {
		if got.FromOutside || !got.Died || !strings.HasPrefix(got.Cause, o.told) {
			h.t.Fatalf("%s: the claim records %+v, want a death's record", when, got)
		}
		return
	}
	cause, outside := endFromOutside, !o.displacedFirst || o.readsOutside()
	switch {
	case o.cause != "":
		cause = o.cause
	case o.displacedFirst:
		cause = endDisplaced
	}
	if got.FromOutside != outside || got.Displaced != o.displacedFirst || got.Cause != cause || got.Tells() != (o.told != "") {
		h.t.Fatalf("%s: the claim records %+v, want a record under %q, from outside the pod %v and displaced's %v, that tells %v",
			when, got, cause, outside, o.displacedFirst, o.told != "")
	}
}

func (o outsideOrder) wantTold(h *harness, sent int, task string) {
	h.t.Helper()
	if task == "" && o.told == "" {
		h.wantPrompts(sent)
		return
	}
	told := h.wantPrompts(sent + 1)[sent].Message
	if task != "" && !strings.HasSuffix(told, task) {
		h.t.Fatalf("the relaunched role was sent %q, want the task %q the claim held", told, task)
	}
	says := "ended because " + o.told
	if !o.death {
		says += "."
	}
	switch {
	case o.told == "" && strings.Contains(told, "ended because"):
		h.t.Fatalf("the relaunched role was sent %q, want nothing told of an end that cut off no work", told)
	case o.told != "" && !strings.Contains(told, says):
		h.t.Fatalf("the relaunched role was sent %q, want it to say %q", told, says)
	case !o.death && strings.Contains(told, "the process died"):
		h.t.Fatalf("the relaunched role was sent %q, want an end from outside the pod never told as a death", told)
	case o.death && strings.Contains(told, endFromOutside):
		h.t.Fatalf("the relaunched role was sent %q, want a death never told as an end from outside the pod", told)
	}
}
