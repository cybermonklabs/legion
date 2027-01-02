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
	stoodInTurn         outsideStood = "in the first turn of its session"
	stoodInMessageTurn  outsideStood = "in a later turn"
	stoodHoldingNothing outsideStood = "ready with no turn begun"
)

type endWrite string

const (
	writeTaken         endWrite = "taken"
	writeRefused       endWrite = "refused"
	writeUnknownLanded endWrite = "of unknown outcome, landed"
	writeUnknownLost   endWrite = "of unknown outcome, not landed"
)

func (w endWrite) stored() bool { return w == writeTaken || w == writeUnknownLanded }

type nextEvent string

const (
	atReplay               nextEvent = "the boot's replay"
	atReplayAtPlace        nextEvent = "the boot's replay at the place its pass took"
	atReportOutside        nextEvent = "the report read again as outside"
	atReportNeither        nextEvent = "the report read neither way"
	atReportRefused        nextEvent = "the report read neither way, its relaunch refused"
	atReportOutsideRefused nextEvent = "a minute on, the report read as outside, its relaunch refused"
	atReportOutsideQueued  nextEvent = "the report read as outside, behind another claim's wake"
)

type outsideCell struct {
	stood       outsideStood
	write       endWrite
	restart     bool
	replayFirst bool
	outside     bool
}

func (c outsideCell) cannotHappen() string {
	switch {
	case c.replayFirst && !c.restart:
		return "a replay with no boot"
	case c.replayFirst && !c.write.stored():
		return "a replay of no stored end"
	}
	return ""
}

func (c outsideCell) String() string {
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
	return fmt.Sprintf("%s, the write of the end %s, %s, %s, %s", c.stood, c.write, restart, first, reading)
}

func (c outsideCell) order(n int) outsideOrder {
	o := outsideOrder{name: fmt.Sprintf("row %d: %s", n, c), stood: c.stood, write: c.write, restart: c.restart, told: endFromOutside}
	if c.stood == stoodHoldingNothing {
		o.told = ""
	}
	report := atReportOutside
	if !c.outside {
		report = atReportNeither
	}
	switch {
	case c.replayFirst:
		o.at = []nextEvent{atReplay, report}
	case c.restart && c.write.stored():
		o.at = []nextEvent{report, atReplay}
	default:
		o.at = []nextEvent{report}
	}
	if c.restart && !c.write.stored() && !c.outside {
		o.death = true
		if c.stood != stoodHoldingNothing {
			o.told = "the process died"
		}
	}
	return o
}

func possibleOrders(t *testing.T) []outsideOrder {
	t.Helper()
	var orders []outsideOrder
	ruled := map[string]int{}
	for _, stood := range []outsideStood{stoodInTurn, stoodHoldingNothing} {
		for _, write := range []endWrite{writeTaken, writeRefused, writeUnknownLanded, writeUnknownLost} {
			for _, restart := range []bool{false, true} {
				for _, replayFirst := range []bool{false, true} {
					for _, outside := range []bool{true, false} {
						c := outsideCell{stood, write, restart, replayFirst, outside}
						if rule := c.cannotHappen(); rule != "" {
							ruled[rule]++
							continue
						}
						orders = append(orders, c.order(len(orders)+1))
					}
				}
			}
		}
	}
	want := map[string]int{"a replay with no boot": 16, "a replay of no stored end": 8}
	if !maps.Equal(ruled, want) || len(orders) != 40 {
		t.Fatalf("the product leaves %d cells, its rules taking %v; want the table's 40, the rules taking %v",
			len(orders), ruled, want)
	}
	return orders
}

func besideTheProduct() []outsideOrder {
	return []outsideOrder{
		{
			name:  "beside the product: ready with no turn begun, restart, the report read neither way, then the replay",
			stood: stoodHoldingNothing, write: writeTaken, restart: true, at: []nextEvent{atReportNeither, atReplay},
		},
		{
			name:  "beside the product: in a later turn, restart, the report read neither way, then the replay",
			stood: stoodInMessageTurn, write: writeTaken, restart: true, at: []nextEvent{atReportNeither, atReplay}, told: endFromOutside,
		},
		{
			name:  "beside the product: the relaunch refused at D1 and at D2, then the report read neither way",
			stood: stoodInTurn, write: writeTaken, refused: true, restart: true,
			at: []nextEvent{atReportRefused, atReportNeither}, told: endFromOutside,
		},
		{
			name:  "beside the product: the earlier daemon's cause, restart, the replay alone",
			stood: stoodInTurn, write: writeTaken, cause: earlierOutsideWords, restart: true,
			at: []nextEvent{atReplay}, told: earlierOutsideWords,
		},
		{
			name:  "beside the product: the earlier daemon's cause, restart, the report read neither way, then the replay",
			stood: stoodInTurn, write: writeTaken, cause: earlierOutsideWords, restart: true,
			at: []nextEvent{atReportNeither, atReplay}, told: earlierOutsideWords,
		},
		{
			name:  "beside the product: the write refused, restart, the replay at its place over no decision, then the report read outside",
			stood: stoodInTurn, write: writeRefused, restart: true,
			at: []nextEvent{atReplayAtPlace, atReportOutside}, told: endFromOutside,
		},
		{
			name:  "beside the product: the write of unknown outcome not landed, restart, the replay at its place over no decision, then the report read outside",
			stood: stoodInTurn, write: writeUnknownLost, restart: true,
			at: []nextEvent{atReplayAtPlace, atReportOutside}, told: endFromOutside,
		},
		{
			name:  "beside the product: the first report read neither way and judged and not decided, then the report read as outside, its relaunch refused, then the report read as outside behind another claim's wake",
			stood: stoodInTurn, firstNeither: true, undecided: true, write: writeTaken,
			at:    []nextEvent{atReportOutsideRefused, atReportOutsideQueued},
			death: true, told: "the process died",
		},
		{
			name:  "beside the product: the first report read neither way, its relaunch refused, then the report read as outside three times a minute apart, its relaunch refused",
			stood: stoodInTurn, firstNeither: true, write: writeTaken, refused: true,
			at:    []nextEvent{atReportOutsideRefused, atReportOutsideRefused, atReportOutsideRefused, atReportOutsideQueued},
			death: true, told: "the process died",
		},
		{
			name:  "beside the product: ready with no turn begun, the first report read neither way, restart, the report read as outside, then the replay at the place the boot's pass took",
			stood: stoodHoldingNothing, firstNeither: true, write: writeTaken, restart: true,
			at: []nextEvent{atReportOutside, atReplayAtPlace}, death: true,
		},
		{
			name:  "beside the product: displaced first, its relaunch refused, restart, the report read as outside, its relaunch refused, then the report read as outside behind another claim's wake",
			stood: stoodInTurn, displacedFirst: true, write: writeTaken, refused: true, restart: true,
			at: []nextEvent{atReportOutsideRefused, atReportOutsideQueued}, told: endDisplaced,
		},
		{
			name:  "beside the product: displaced first, its relaunch refused, restart, the report read neither way, its relaunch refused, then the report read neither way",
			stood: stoodInTurn, displacedFirst: true, write: writeTaken, refused: true, restart: true,
			at: []nextEvent{atReportRefused, atReportNeither}, told: endDisplaced,
		},
		{
			name:  "beside the product: displaced first, its relaunch refused, restart, then the report read neither way",
			stood: stoodInTurn, displacedFirst: true, write: writeTaken, refused: true, restart: true,
			at: []nextEvent{atReportNeither}, told: endDisplaced,
		},
		{
			name:  "beside the product: ready with no turn begun, displaced first, its relaunch refused, restart, then the report read neither way",
			stood: stoodHoldingNothing, displacedFirst: true, write: writeTaken, refused: true, restart: true,
			at: []nextEvent{atReportNeither},
		},
	}
}

type outsideOrder struct {
	name           string
	stood          outsideStood
	write          endWrite
	refused        bool
	undecided      bool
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

func (s *unknownOutcomeStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if s.landed {
		if _, err := s.memStore.PutClaim(ctx, c); err != nil {
			return false, err
		}
	}
	return false, brokenConnection()
}

func TestAnEndFromOutsideMetAgainIsContinuedUnchargedInEveryPossibleOrder(t *testing.T) {
	t.Parallel()
	for _, o := range append(possibleOrders(t), besideTheProduct()...) {
		t.Run(o.name, o.walk)
	}
}

func (o outsideOrder) walk(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	o.stand(h)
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
	raised := !o.undecided && !o.refused
	if raised {
		h.wantWaitingWake(WakeLaunch)
	}
	answerEveryWrite(h)
	if o.displacedFirst {
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Uncertain, At: h.clock.Now()}})
	}
	if o.firstNeither && !o.undecided {
		o.wantCharged(h, "the end at D1", raised)
	} else {
		h.wantNothingCharged("the end at D1")
	}
	o.wantStoredAtD1(h, read)
	if o.cause != "" {
		c := h.store.load(h.token)
		c.EndedWork.Cause = o.cause
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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
		raised = raised || !slices.Contains([]nextEvent{atReportRefused, atReportOutsideRefused}, ev)
		want(string(ev), outsideEndQueued(h), o.deathStands(h, read), deathUnjudged(h, ended))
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
	want("a repeated report", turnEnd.see(h), outsideEndQueued(h), o.deathStands(h, read), deathUnjudged(h, ended))

	h.wantWaitingWake(WakeLaunch)
	h.advanceToTurn(h.m)
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("resumed %+v from %+v, want the claim's own recorded session after the ended incarnation",
			resume.Spec, resume.Previous)
	}
	o.wantCharged(h, "the relaunch", raised)
	want("the relaunch", turnEnd.see(h))
	o.wantRecord(h, read, "the relaunch")

	o.wantTold(h)
	h.relaunched()
	if o.death {
		h.wantBudgets(Budgets{Deaths: o.deaths()})
	} else {
		h.wantNothingCharged("the relaunch's ready")
	}
	want("the relaunch's ready", turnEnd.see(h))
}

func (o outsideOrder) stand(h *harness) {
	h.t.Helper()
	switch o.stood {
	case stoodInTurn:
		h.reach(StateWorking)
	case stoodInMessageTurn:
		h.reach(StateIdle)
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: h.token})
		h.advance(time.Minute)
	default:
		h.reach(StateReady)
	}
}

func (o outsideOrder) breakD1(h *harness) {
	switch o.write {
	case writeRefused:
		h.store.fail("PutClaim", errStoreRefused)
	case writeUnknownLanded, writeUnknownLost:
		h.m.deps.Store = &unknownOutcomeStore{memStore: h.store, landed: o.write == writeUnknownLanded}
	}
	if o.undecided {
		h.m.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return false, errStoreRefused }
	}
	if o.refused {
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	}
}

func (o outsideOrder) d1Fails() bool {
	return o.write != writeTaken || o.undecided || o.refused
}

func (o outsideOrder) wantStoredAtD1(h *harness, read uint64) {
	h.t.Helper()
	stored := h.store.load(h.token)
	recorded := stored.EndedWork.FromOutside && stored.EndedWork.Generation == read
	wantRecord := o.write.stored() && !o.firstNeither && !o.displacedFirst
	wantDecision := o.write.stored() && !o.undecided && !o.displacedFirst
	if recorded != wantRecord || stored.DeathCharged != wantDecision {
		h.t.Fatalf("D1's store holds the record %+v and deathCharged=%v, want the record of the end from outside stored %v and a decision stored %v",
			stored.EndedWork, stored.DeathCharged, wantRecord, wantDecision)
	}
	if got := stored.EndedWork; o.displacedFirst && (got.Cause != endDisplaced || !got.Displaced || got.Generation != read) {
		h.t.Fatalf("D1's store holds the record %+v, want displaced's record of the ended launch %d", got, read)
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
	h.store.fail("PutClaim", nil)
	h.m.deps.TaskClaim = nil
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

func (o outsideOrder) wantTold(h *harness) {
	h.t.Helper()
	e := h.claim().EndedWork
	if o.told == "" {
		if e.Tells() {
			h.t.Fatalf("the relaunched claim records %+v, want nothing told of an end that cut off no work", e)
		}
		return
	}
	says := "ended because " + o.told
	if !o.death {
		says += "."
	}
	words := RelaunchSentence(e)
	switch {
	case !e.Tells() || !strings.Contains(words, says):
		h.t.Fatalf("the relaunched claim's record says %q, want it to tell %q", words, says)
	case !o.death && strings.Contains(words, "the process died"):
		h.t.Fatalf("the relaunched claim's record says %q, want an end from outside the pod never told as a death", words)
	case o.death && strings.Contains(words, endFromOutside):
		h.t.Fatalf("the relaunched claim's record says %q, want a death never told as an end from outside the pod", words)
	}
}
