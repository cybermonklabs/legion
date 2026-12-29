package independent

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	phaseAdmitted         = "admitted"
	phaseAwaitingPerson   = "awaiting_person"
	phaseAwaitingChildren = "awaiting_children"
	phasePlanning         = "planning"
	phaseImplementing     = "implementing"
	phaseTesting          = "testing"
	phaseReviewing        = "reviewing"
	phaseAccepting        = "accepting"
	phaseRetro            = "retro"
	phaseMerging          = "merging"
	phaseAwaitingMerge    = "awaiting_merge"
	phaseHeld             = "held"
)

const (
	phaseDesign = "design"
	phaseQueued = "queued"
)

const phaseDone = "done"

const (
	statusTriage = "triage"
	statusDone   = "done"
)

const (
	fieldPhase        = "phase"
	fieldSlot         = "slot"
	fieldWaitingOn    = "waiting_on"
	fieldTree         = "tree"
	fieldClaimPrefix  = "claim."
	fieldInTurnPrefix = "in_turn."
)

var parkedStatuses = []string{"backlog", "icebox"}

const noRole = "no_role"

var bars = []struct {
	role   string
	phases []string
}{
	{"architect", []string{phaseDesign, phaseAccepting}},
	{"planner", []string{phasePlanning}},
	{"implementer", []string{phaseImplementing, phaseRetro}},
	{"tester", []string{phaseTesting}},
	{"reviewer", []string{phaseReviewing}},
	{"merger", []string{phaseMerging, phaseAwaitingMerge}},
	{noRole, []string{phaseAwaitingPerson, phaseAwaitingChildren, phaseHeld}},
}

const (
	segmentPerson = iota
	segmentTurn
	segmentCI
	segmentChildren
	segmentIdle
	segmentCount
)

var segmentNames = [segmentCount]string{"waiting_on_person", "in_a_turn", "ci_wait", "waiting_on_children", "idle"}

var childWorkingPhases = []string{
	phasePlanning, phaseImplementing, phaseTesting, phaseReviewing, phaseAccepting,
	phaseRetro, phaseMerging, phaseAwaitingMerge, phaseAwaitingChildren,
}

var (
	sentBackFrom     = []string{phaseTesting, phaseReviewing, phaseAccepting, phaseRetro, phaseMerging, phaseAwaitingMerge}
	sentBackStatuses = []string{"testing", "needs_review", "retro"}
)

const (
	classAtDesign   = "in_tree_at_design"
	classLater      = "in_tree_later"
	classOutOfTree  = "out_of_tree"
	classController = "by_the_controller"
)

var classes = []string{classAtDesign, classLater, classOutOfTree, classController}

type phaseSpan struct {
	phase   string
	stretch span
}

type timeline struct {
	spans         []phaseSpan
	firstObserved int
}

type bar struct {
	holds    bool
	segments [segmentCount]float64
}

func (b bar) hours() float64 {
	total := 0.0
	for _, hours := range b.segments {
		total += hours
	}
	return total
}

type values struct {
	root             bool
	started          bool
	workHours        float64
	bars             map[string]bar
	idle             map[string]float64
	slotWait         float64
	reviewRounds     int
	sentBack         bool
	afterFirstReview float64
	children         int
	parked           map[string]float64
}

type reading struct {
	population *population
	roots      map[string]string
	children   map[string][]string
	sampled    map[string][]phaseSpan
	timelines  map[string]timeline
	worked     map[string][]span
	slots      map[string][]span
}

func newReading(held *population) *reading {
	r := &reading{
		population: held,
		roots:      map[string]string{},
		children:   map[string][]string{},
		sampled:    map[string][]phaseSpan{},
		timelines:  map[string]timeline{},
		worked:     map[string][]span{},
		slots:      map[string][]span{},
	}
	for _, key := range held.keys {
		if root := r.rootOf(key); root != key {
			r.children[root] = append(r.children[root], key)
		}
	}
	r.keepTreeAsks()
	return r
}

func (r *reading) valuesOf(key string) values {
	worked := r.workedOf(key)
	_, started := r.firstWork(key)
	result := values{
		root:      r.rootOf(key) == key,
		started:   started,
		workHours: rounded(hoursOf(worked)),
		bars:      r.barsOf(key, worked),
		idle:      r.idleByRole(key, worked),
		slotWait:  rounded(r.slotWait(key)),
		children:  len(r.children[key]),
		parked:    map[string]float64{},
	}
	if at, works := r.firstWork(key); works {
		life := []span{{from: at, to: r.population.end(key)}}
		for _, status := range parkedStatuses {
			sat := markStretches(r.population.issues[key].statusMarks, r.population.end(key), func(value string) bool { return value == status })
			result.parked[status] = hoursOf(intersect(life, sat))
		}
	}
	result.reviewRounds, result.sentBack, result.afterFirstReview = r.rework(key, worked)
	return result
}

func (r *reading) workedOf(key string) []span {
	if held, measured := r.worked[key]; measured {
		return held
	}
	var worked []span
	if at, works := r.firstWork(key); works {
		end := r.population.end(key)
		life := []span{{from: at, to: end}}
		queued := phaseStretches(r.timelineOf(key).spans, phaseQueued)
		worked = subtract(subtract(subtract(life, r.parked(key)), queued), r.outOfWorkflow(key))
	}
	r.worked[key] = worked
	return worked
}

func (r *reading) parked(key string) []span {
	return markStretches(r.population.issues[key].statusMarks, r.population.end(key), func(value string) bool {
		return slices.Contains(parkedStatuses, value)
	})
}

func (r *reading) outOfWorkflow(key string) []span {
	end := r.population.end(key)
	drawn := r.timelineOf(key)
	sampledFrom := end
	if drawn.firstObserved < len(drawn.spans) {
		sampledFrom = drawn.spans[drawn.firstObserved].stretch.from
	}
	out := phaseStretches(drawn.spans[drawn.firstObserved:], phaseDone)
	statuses := r.population.issues[key].statusMarks
	closing := len(statuses)
	for closing > 0 && statuses[closing-1].value == statusDone {
		closing--
	}
	until := end
	if closing < len(statuses) {
		until = statuses[closing].at
	}
	logged := markStretches(statuses[:closing], until, func(value string) bool {
		return value == statusTriage || value == statusDone
	})
	return normalize(append(out, intersect(logged, []span{{to: sampledFrom}})...))
}

func (r *reading) firstWork(key string) (time.Time, bool) {
	held := r.population.issues[key]
	var first time.Time
	for _, at := range held.firstRoleEvent {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if !first.IsZero() {
		return first, true
	}
	for _, handed := range held.handoffs {
		if first.IsZero() || handed.at.Before(first) {
			first = handed.at
		}
	}
	return first, !first.IsZero()
}

func (r *reading) barsOf(key string, worked []span) map[string]bar {
	claims := [segmentCount][]span{
		segmentPerson:   r.personStretches(key),
		segmentTurn:     r.turnStretches(key),
		segmentChildren: r.childrenStretches(key),
	}
	drawn := r.timelineOf(key).spans
	shared := make(map[string]bar, len(bars))
	for _, one := range bars {
		rest := intersect(phaseStretches(drawn, one.phases...), worked)
		part := bar{holds: len(rest) > 0}
		for segment := range segmentIdle {
			taken := intersect(rest, claims[segment])
			part.segments[segment] = rounded(hoursOf(taken))
			rest = subtract(rest, taken)
		}
		part.segments[segmentIdle] = rounded(hoursOf(rest))
		shared[one.role] = part
	}
	return shared
}

func (r *reading) personStretches(key string) []span {
	held := r.population.issues[key]
	rootKey := r.rootOf(key)
	root := r.population.issues[rootKey]
	if root == nil {
		root, rootKey = held, key
	}
	stretches := markStretches(phaseMarks(root.observed[fieldPhase]), r.population.end(rootKey),
		func(value string) bool { return jsonString(value) == phaseAwaitingPerson })
	answered := answeredAts(root)
	for _, turn := range held.askTurns {
		for _, at := range answered {
			if at.After(turn.from) && at.Before(turn.to) {
				turn.to = at
				break
			}
		}
		stretches = append(stretches, turn)
	}
	return normalize(stretches)
}

func (r *reading) turnStretches(key string) []span {
	held := r.population.issues[key]
	var stretches []span
	for field, marks := range held.observed {
		if inTurn := turnMark(field); inTurn != nil {
			stretches = append(stretches, markStretches(marks, r.population.end(key), inTurn)...)
		}
	}
	return normalize(stretches)
}

func turnMark(field string) func(value string) bool {
	switch {
	case strings.HasPrefix(field, fieldInTurnPrefix):
		return func(value string) bool { return strings.TrimSpace(value) == "true" }
	case strings.HasPrefix(field, fieldClaimPrefix):
		return func(value string) bool { return jsonString(value) == "working" }
	}
	return nil
}

func (r *reading) childrenStretches(key string) []span {
	if r.rootOf(key) != key {
		return nil
	}
	var stretches []span
	for _, child := range r.children[key] {
		working := phaseStretches(r.timelineOf(child).spans, childWorkingPhases...)
		stretches = append(stretches, intersect(working, r.workedOf(child))...)
	}
	return normalize(stretches)
}

func (r *reading) rework(key string, worked []span) (int, bool, float64) {
	drawn := r.timelineOf(key)
	before := r.population.issues[key].statusMarks
	if drawn.firstObserved < len(drawn.spans) {
		from := drawn.spans[drawn.firstObserved].stretch.from
		if cut := slices.IndexFunc(before, func(recorded mark) bool { return !recorded.at.Before(from) }); cut >= 0 {
			before = before[:cut]
		}
	}
	rounds, sentBack := 0, false
	var firstReview *time.Time
	statuses := changes(before)
	for index, one := range statuses {
		if one.value == "needs_review" {
			rounds++
			if firstReview == nil {
				at := one.at
				firstReview = &at
			}
		}
		if index > 0 && one.value == "in_progress" && slices.Contains(sentBackStatuses, statuses[index-1].value) {
			sentBack = true
		}
	}
	for index := drawn.firstObserved; index < len(drawn.spans); index++ {
		one := drawn.spans[index]
		previous := ""
		if index > 0 {
			previous = drawn.spans[index-1].phase
		}
		if one.phase == phaseReviewing && previous != phaseReviewing {
			rounds++
		}
		if firstReview == nil && one.phase == phaseReviewing {
			at := one.stretch.from
			firstReview = &at
		}
		if one.phase == phaseImplementing && slices.Contains(sentBackFrom, beforeTheWait(drawn.spans, index)) {
			sentBack = true
		}
	}
	after := 0.0
	if firstReview != nil {
		since := intersect(worked, []span{{from: *firstReview, to: r.population.end(key)}})
		after = hoursOf(intersect(since, phaseStretches(drawn.spans, phaseImplementing, phaseTesting)))
	}
	return rounds, sentBack, rounded(after)
}

func beforeTheWait(spans []phaseSpan, index int) string {
	for before := index - 1; before >= 0; before-- {
		if spans[before].phase != phaseAwaitingChildren {
			return spans[before].phase
		}
	}
	return ""
}

func changes(marks []mark) []mark {
	var moved []mark
	for _, one := range marks {
		if len(moved) > 0 && moved[len(moved)-1].value == one.value {
			continue
		}
		moved = append(moved, one)
	}
	return moved
}

func (r *reading) timelineOf(key string) timeline {
	if held, drawn := r.timelines[key]; drawn {
		return held
	}
	observed := slices.Clone(r.sampledOf(key))
	steps := phaseSteps(r.logMarks(key))
	until := r.population.end(key)
	if len(observed) > 0 {
		until = observed[0].stretch.from
		if cut := slices.IndexFunc(steps, func(step logMark) bool { return !step.at.Before(until) }); cut >= 0 {
			steps = steps[:cut]
		}
	}
	if at, works := r.firstWork(key); works {
		switch {
		case len(steps) > 0 && at.Before(steps[0].at):
			steps[0].at = at
		case len(steps) == 0 && len(observed) > 0 && at.Before(observed[0].stretch.from):
			observed[0].stretch.from = at
		}
	}
	logged := loggedPhases(steps, until)
	drawn := timeline{spans: append(logged, observed...), firstObserved: len(logged)}
	r.timelines[key] = drawn
	return drawn
}

func (r *reading) sampledOf(key string) []phaseSpan {
	if held, drawn := r.sampled[key]; drawn {
		return held
	}
	marks := phaseMarks(r.population.issues[key].observed[fieldPhase])
	end := r.population.end(key)
	slots := r.slotStretches(key)
	var drawn []phaseSpan
	for index, recorded := range marks {
		phase := jsonString(recorded.value)
		stretch := span{from: recorded.at, to: end}
		if index+1 < len(marks) {
			stretch.to = marks[index+1].at
		}
		if stretch.length() == 0 {
			continue
		}
		if phase != phaseAdmitted {
			drawn = append(drawn, phaseSpan{phase: phase, stretch: stretch})
			continue
		}
		holding := intersect([]span{stretch}, slots)
		for _, designing := range holding {
			drawn = append(drawn, phaseSpan{phase: phaseDesign, stretch: designing})
		}
		for _, waiting := range subtract([]span{stretch}, holding) {
			drawn = append(drawn, phaseSpan{phase: phaseQueued, stretch: waiting})
		}
	}
	slices.SortFunc(drawn, func(a, b phaseSpan) int { return a.stretch.from.Compare(b.stretch.from) })
	r.sampled[key] = drawn
	return drawn
}

func phaseMarks(marks []mark) []mark {
	var named []mark
	for _, recorded := range marks {
		if jsonString(recorded.value) != "" {
			named = append(named, recorded)
		}
	}
	return named
}

func (r *reading) slotStretches(key string) []span {
	if kept, measured := r.slots[key]; measured {
		return kept
	}
	held := r.population.issues[key]
	type read struct{ slot, phase *mark }
	reads := map[int64]*read{}
	var moments []time.Time
	readAt := func(at time.Time) *read {
		if found, seen := reads[at.UnixNano()]; seen {
			return found
		}
		fresh := &read{}
		reads[at.UnixNano()] = fresh
		moments = append(moments, at)
		return fresh
	}
	for index := range held.observed[fieldSlot] {
		readAt(held.observed[fieldSlot][index].at).slot = &held.observed[fieldSlot][index]
	}
	for index := range held.observed[fieldPhase] {
		readAt(held.observed[fieldPhase][index].at).phase = &held.observed[fieldPhase][index]
	}
	slices.SortFunc(moments, time.Time.Compare)
	var stretches []span
	var from time.Time
	holding, gone := false, false
	for _, at := range moments {
		one := reads[at.UnixNano()]
		drops := one.phase != nil && jsonString(one.phase.value) == ""
		holds := holding
		switch {
		case one.slot != nil && one.slot.value != "" && one.slot.value != "null":
			holds = true
		case one.slot != nil && !drops:
			holds = false
		case one.slot == nil && one.phase != nil && !drops && gone:
			holds = false
		}
		if one.phase != nil {
			gone = drops
		}
		if holds && !holding {
			from = at
		}
		if !holds && holding {
			stretches = append(stretches, span{from: from, to: at})
		}
		holding = holds
	}
	if holding {
		stretches = append(stretches, span{from: from, to: r.population.end(key)})
	}
	r.slots[key] = normalize(stretches)
	return r.slots[key]
}

const (
	fromRole = iota
	fromHandoff
	fromStatus
)

type logMark struct {
	at     time.Time
	source int
	phase  string
}

var rolePhase = map[string]string{
	"architect":   phaseDesign,
	"planner":     phasePlanning,
	"implementer": phaseImplementing,
	"tester":      phaseTesting,
	"reviewer":    phaseReviewing,
	"merger":      phaseMerging,
}

var handoffStarts = map[string]string{
	"plan":      phaseImplementing,
	"implement": phaseTesting,
	"test":      phaseReviewing,
	"review":    phaseAccepting,
}

var phaseOrder = []string{
	phaseDesign, phasePlanning, phaseImplementing, phaseTesting, phaseReviewing, phaseAccepting, phaseRetro,
	phaseMerging,
}

func loggedPhases(steps []logMark, until time.Time) []phaseSpan {
	drawn := make([]phaseSpan, 0, len(steps))
	for index, step := range steps {
		stretch := span{from: step.at, to: until}
		if index+1 < len(steps) && steps[index+1].at.Before(until) {
			stretch.to = steps[index+1].at
		}
		if stretch.length() <= 0 {
			continue
		}
		drawn = append(drawn, phaseSpan{phase: step.phase, stretch: stretch})
	}
	return drawn
}

func (r *reading) logMarks(key string) []logMark {
	held := r.population.issues[key]
	var marks []logMark
	for role, at := range held.firstRoleEvent {
		if phase, works := rolePhase[role]; works && role != "architect" {
			marks = append(marks, logMark{at: at, source: fromRole, phase: phase})
		}
	}
	if at, designed := held.firstRoleEvent["architect"]; designed {
		if slots := r.slotStretches(key); len(slots) > 0 && slots[0].from.Before(at) {
			at = slots[0].from
		}
		marks = append(marks, logMark{at: at, source: fromRole, phase: phaseDesign})
	}
	for _, handed := range held.handoffs {
		if phase, starts := handoffStarts[handed.phase]; starts {
			marks = append(marks, logMark{at: handed.at, source: fromHandoff, phase: phase})
		}
	}
	previous := ""
	for _, recorded := range held.statusMarks {
		if recorded.value == previous {
			continue
		}
		if phase, names := statusPhase(previous, recorded.value); names {
			marks = append(marks, logMark{at: recorded.at, source: fromStatus, phase: phase})
		}
		previous = recorded.value
	}
	slices.SortFunc(marks, func(a, b logMark) int {
		if at := a.at.Compare(b.at); at != 0 {
			return at
		}
		if source := a.source - b.source; source != 0 {
			return source
		}
		return slices.Index(phaseOrder, a.phase) - slices.Index(phaseOrder, b.phase)
	})
	return marks
}

func phaseSteps(marks []logMark) []logMark {
	var steps []logMark
	reached := -1
	sentBack := false
	for _, one := range marks {
		rank := slices.Index(phaseOrder, one.phase)
		if one.source == fromRole && (sentBack || rank <= reached) {
			continue
		}
		if one.source == fromStatus && one.phase == phaseImplementing {
			sentBack = true
		}
		reached = max(reached, rank)
		last := len(steps) - 1
		if last >= 0 && steps[last].phase == one.phase {
			continue
		}
		if last >= 0 && steps[last].at.Equal(one.at) {
			steps[last].phase = one.phase
			if last > 0 && steps[last-1].phase == one.phase {
				steps = steps[:last]
			}
			continue
		}
		steps = append(steps, one)
	}
	return steps
}

func statusPhase(previous, status string) (string, bool) {
	switch status {
	case "testing":
		return phaseTesting, true
	case "needs_review":
		return phaseReviewing, true
	case "retro":
		return phaseRetro, true
	case "in_progress":
		if slices.Contains(sentBackStatuses, previous) {
			return phaseImplementing, true
		}
	}
	return "", false
}

func (r *reading) rootOf(key string) string {
	if root, walked := r.roots[key]; walked {
		return root
	}
	root := r.walkToRoot(key)
	r.roots[key] = root
	return root
}

func (r *reading) walkToRoot(key string) string {
	climbed := map[string]bool{}
	at := key
	for !climbed[at] {
		climbed[at] = true
		held := r.population.issues[at]
		if held == nil {
			return at
		}
		if held.tree != "" {
			if held.tree == at || climbed[held.tree] {
				return held.tree
			}
			at = held.tree
			continue
		}
		if held.parent == "" {
			return at
		}
		above := r.population.issues[held.parent]
		if above == nil || !(above.reported || above.worked()) {
			return at
		}
		at = held.parent
	}
	return at
}

func (r *reading) topOf(key string) string {
	climbed := map[string]bool{}
	at := key
	for !climbed[at] {
		climbed[at] = true
		held := r.population.issues[at]
		if held == nil || held.parent == "" {
			return at
		}
		at = held.parent
	}
	return at
}

func (r *reading) keepTreeAsks() {
	for _, turn := range r.population.asks {
		held := r.population.issues[turn.on]
		if held == nil || turn.by == "" || r.rootOf(turn.on) != r.rootOf(turn.by) {
			continue
		}
		held.askTurns = append(held.askTurns, turn.stretch)
	}
	for _, key := range r.population.keys {
		slices.SortFunc(r.population.issues[key].askTurns, func(a, b span) int { return a.from.Compare(b.from) })
	}
}

func (r *reading) classOf(filed filing) string {
	if filed.filer.controller {
		return classController
	}
	filer := r.population.issues[filed.filer.issue]
	if filer == nil || filed.parent == "" || r.topOf(filed.parent) != r.topOf(filer.key) {
		return classOutOfTree
	}
	if implemented, started := filer.firstRoleEvent["implementer"]; started && !filed.at.Before(implemented) {
		return classLater
	}
	return classAtDesign
}

func answeredAts(held *issue) []time.Time {
	var answered []time.Time
	for _, recorded := range held.observed[fieldWaitingOn] {
		var wait struct {
			AnsweredAt string `json:"answeredAt"`
		}
		if err := json.Unmarshal([]byte(recorded.value), &wait); err != nil || wait.AnsweredAt == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339, wait.AnsweredAt); err == nil {
			answered = append(answered, at)
		}
	}
	slices.SortFunc(answered, func(a, b time.Time) int { return a.Compare(b) })
	return answered
}

func phaseStretches(drawn []phaseSpan, phases ...string) []span {
	var stretches []span
	for _, one := range drawn {
		if slices.Contains(phases, one.phase) {
			stretches = append(stretches, one.stretch)
		}
	}
	return normalize(stretches)
}

func rounded(value float64) float64 {
	return math.Round(value*1e4) / 1e4
}
