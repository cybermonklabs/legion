package cievents

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	recoverySeed      = 13935
	drawnPasses       = 40
	passesInAHistory  = 10 * drawnPasses
	objectsPerPass    = 130
	slowFailure       = 11 * time.Second
	periodsWithNoPass = 172.0 / 2241
	failsThenFills    = "a read that main did not send fails, then other callers fill the window"
	failingMinute     = "a minute in which every read fails"
	eighteenthPass    = "an eighteenth pass within 65 minutes"
	nearTheCeiling    = "other callers bring each limit near 60%"

	latestInTheOutage   = 30 * time.Minute
	latestWithTheCount  = 5 * time.Minute
	othersInFiveMinutes = 0.045
	hoursNearTheCeiling = 6
	latestAfterMain     = 6 * time.Hour
	owedAtTheStart      = objectsPerPass * drawnPasses
	mostOwedAlone       = 1100
	roundsOfLosses      = 4
	mostGraphQLInAnHour = CIRepairPassesPerHour*(statusQueriesPerPass+NeedGraphQLReadsPerPass) + passesWithStatusesAlone*CIRepairReadsPerPass
)

type owedWork struct {
	name     string
	accounts int
	statuses float64
	each     float64
	ranges   int
	losesOn  bool
	onlyB    bool
}

const (
	outageSlice = iota
	eachAlone
	statusesAlone
	mixedWork
	outageSliceOfBoth
	eachAloneOfBoth
	statusesOfBoth
	mixedWorkOfBoth
	shortRanges
	lossesGoOn
	lossesOfBGoOn
)

var owedWorks = []owedWork{
	{name: "a part of the outage, 1 installation", accounts: 1},
	{name: "REST objects, each on its own head, 1 installation", accounts: 1, each: 1},
	{name: "statuses, 1 installation", accounts: 1, statuses: 1},
	{name: "all three, 1 installation", accounts: 1, statuses: 0.5, each: 0.5},
	{name: "a part of the outage, 2 installations", accounts: 2},
	{name: "REST objects, each on its own head, 2 installations", accounts: 2, each: 1},
	{name: "statuses, 2 installations", accounts: 2, statuses: 1},
	{name: "all three, 2 installations", accounts: 2, statuses: 0.5, each: 0.5},
	{name: "two statuses and two REST objects in each range of loss, 1 installation", accounts: 1, statuses: 0.5, each: 0.99, ranges: 4},
	{name: "REST objects, each on its own head, more of them lost while the drain runs, 1 installation", accounts: 1, each: 1, losesOn: true},
	{name: "REST objects of B, each on its own head, more of them lost while the drain runs", accounts: 2, each: 1, losesOn: true, onlyB: true},
}

type historyKind struct {
	name      string
	sevenDays bool
	works     []int
	passes    func() []leasedPass
	draw      func(rng *rand.Rand, draw int, h *recoveryHistory)
	aim       func(draw int, h *recoveryHistory, main *recoveryRun, rule recoveryRule) (*recoveryHistory, bool)
}

func recoveryDraws(t *testing.T) int {
	t.Helper()
	value := os.Getenv("CI_REPAIR_HISTORIES")
	if value == "" {
		return 1
	}
	draws, err := strconv.Atoi(value)
	if err != nil || draws < 1 {
		t.Fatalf("CI_REPAIR_HISTORIES=%q is not a count of at least 1", value)
	}
	return draws
}

func (w owedWork) history(outage *lostObjects, rng *rand.Rand, passes []leasedPass, most int, shareOfB, shareLost float64) *recoveryHistory {
	h := &recoveryHistory{passes: passes, accounts: w.accounts, slower: 1, refused: map[int32]time.Duration{}}
	for account, load := range [2][2]int{{servingLoad.restA, servingLoad.graphQLA}, {servingLoad.restB, servingLoad.graphQLB}} {
		for limit := range load {
			h.use[account][limit] = callersUse{limit: gitHubLimit, resets: 20*time.Minute + drawnTime(rng, 40*time.Minute), hourly: []int{load[limit]}}
		}
	}
	h.use[0][statusReads].limit, h.use[1][statusReads].limit = graphQLLimitA, graphQLLimitB
	h.use[0][restReads].timed = beyondDispatch
	d := drawLoss(outage, rng, shareLost, most)
	for i := range most {
		account, lossRange, status := 0, int32(0), rng.Float64() < w.statuses
		if w.accounts == 2 && (w.onlyB || rng.Float64() < shareOfB) {
			account = 1
		}
		if w.ranges > 0 {
			lossRange, status = int32(i/w.ranges), i%2 == 0
		}
		switch {
		case status:
			d.onItsOwnHead(account, commitStatus, lossRange)
		case rng.Float64() < w.each:
			d.onItsOwnHead(account, objectKind(rng.IntN(int(commitStatus))), lossRange)
		default:
			d.ofTheOutage(account, lossRange)
			continue
		}
		d.objects[len(d.objects)-1].stored = int32(int64(i) * int64(outageLasted/time.Second) / int64(most))
	}
	d.sort()
	h.lostObjects = d.lostObjects
	h.countAnswered()
	return h
}

func (h *recoveryHistory) mostAlone() (most int) {
	run := newRecoveryRun(h, theRule())
	for account := range h.accounts {
		scan, alone := &installationScan{recoveryRun: run, pass: &modelPass{}, account: account}, 0
		for _, object := range h.inOrder[account][restReads][everyObject] {
			if _, request, _ := scan.requestOf(object); request == readAlone {
				alone++
			}
		}
		most = max(most, alone)
	}
	return most
}

func (h *recoveryHistory) loseOn(rule recoveryRule, atOnce int) {
	h.lostAt = make([]time.Duration, len(h.objects))
	for i := atOnce; i < len(h.lostAt); i++ {
		h.lostAt[i] = never
	}
	run, lost := newRecoveryRun(h, rule), atOnce
	for i := 0; i < len(h.passes) && lost < len(h.lostAt); i++ {
		run.pass(i)
		for ; lost < len(h.lostAt) && lost-len(run.news) < atOnce; lost++ {
			h.lostAt[lost] = max(run.busyUntil, h.passes[i].at)
		}
	}
	for i := range h.lostAt {
		h.lostAt[i] = min(h.lostAt[i], h.passes[len(h.passes)-1].at)
		h.objects[i].stored = int32((h.lostAt[i] + outageLasted) / time.Second)
	}
}

func drawnTime(rng *rand.Rand, below time.Duration) time.Duration {
	return time.Duration(rng.Int64N(int64(below)))
}

func leasePeriodStart(period int) time.Duration {
	return time.Duration(period)*reconcileLeasePeriod - firstPassIntoLease
}

func passesAtAnyTime(rng *rand.Rand, cutShare float64) []leasedPass {
	var passes []leasedPass
	for period := 1; len(passes) < passesInAHistory; period++ {
		if rng.Float64() < periodsWithNoPass {
			continue
		}
		pass, ends := leasedPass{at: leasePeriodStart(period) + drawnTime(rng, reconcileLeasePeriod)}, leasePeriodStart(period+1)
		for rng.Float64() < cutShare {
			pass.cut = pass.at + drawnTime(rng, []time.Duration{time.Minute, 4 * time.Minute}[rng.IntN(2)])
			passes = append(passes, pass)
			if pass.cut >= ends {
				break
			}
			pass = leasedPass{at: pass.cut + drawnTime(rng, ends-pass.cut)}
		}
		if pass.cut == 0 {
			passes = append(passes, pass)
		}
	}
	return passes
}

func recordedAgain(recorded []leasedPass, from, passes int) []leasedPass {
	again := make([]leasedPass, passes)
	for i := range again {
		again[i] = recorded[(from+i)%len(recorded)]
		round := time.Duration((from+i)/len(recorded)) * recordedPassesLast
		again[i].at += round
		if again[i].cut != 0 {
			again[i].cut += round
		}
	}
	return again
}

func passesOfProduction(rng *rand.Rand, recorded []leasedPass) (passes []leasedPass, clock time.Duration) {
	for {
		from := rng.IntN(len(recorded) - drawnPasses)
		if slices.ContainsFunc(recorded[from:from+drawnPasses], func(p leasedPass) bool { return p.cut != 0 }) {
			continue
		}
		passes = recordedAgain(recorded, from, passesInAHistory)
		back := passes[0].periodEnds() - 2*reconcileLeasePeriod + firstPassIntoLease
		for i := range passes {
			passes[i].at -= back
			if passes[i].cut != 0 {
				passes[i].cut -= back
			}
		}
		return passes, back
	}
}

func eighteenPassesInTheWindow() []leasedPass {
	var passes []leasedPass
	for period := 1; period <= passesInAHistory; period++ {
		pass := leasedPass{at: leasePeriodStart(period) + 10*time.Second}
		if period%3 == 0 && period <= 12 {
			pass.cut = pass.at + 150*time.Second
			passes = append(passes, pass)
			pass = leasedPass{at: pass.cut + 10*time.Second}
		}
		passes = append(passes, pass)
	}
	return passes
}

func readsThatMainDidNotSend(h *recoveryHistory, main *recoveryRun, rule recoveryRule) (found []gitHubSend) {
	run := newRecoveryRun(h, rule)
	sentByMain := make([]int32, len(h.objects))
	for i := range sentByMain {
		sentByMain[i] = -1
	}
	for _, s := range main.sends {
		if s.object >= 0 {
			sentByMain[s.object] = s.pass
		}
	}
	for i := range min(8, len(h.passes)) {
		run.pass(i)
	}
	for _, s := range run.sends {
		if s.object >= 0 && sentByMain[s.object] != s.pass {
			found = append(found, s)
		}
	}
	return found
}

func failsAt(s gitHubSend, takes time.Duration, empty bool) gitHubFault {
	return gitHubFault{from: s.at, to: s.at + 1, account: int(s.account), limit: s.limit, takes: takes, empty: empty}
}

func fillAfter(h *recoveryHistory, main *recoveryRun, s gitHubSend) bool {
	use := &h.use[s.account][s.limit]
	window, own := use.window(s.at), 0
	var last gitHubSend
	for _, m := range main.sends {
		if m.account != s.account || m.limit != s.limit || use.window(m.at) != window {
			continue
		}
		if m.pass <= s.pass+1 {
			own++
			last = m
		}
	}
	if last.pass != s.pass+1 {
		return false
	}
	size := use.limit*ceilingOnMain/100 - use.used(last.at, window) - own
	if size <= 0 {
		return false
	}
	use.bursts = append(slices.Clone(use.bursts), callersBurst{at: s.at + 1, requests: size})
	return true
}

func aimedAt(fails, fills bool) func(int, *recoveryHistory, *recoveryRun, recoveryRule) (*recoveryHistory, bool) {
	return func(draw int, h *recoveryHistory, main *recoveryRun, rule recoveryRule) (*recoveryHistory, bool) {
		for _, s := range readsThatMainDidNotSend(h, main, rule) {
			aimed := *h
			if fills && !fillAfter(&aimed, main, s) {
				continue
			}
			if fails {
				aimed.faults = []gitHubFault{failsAt(s, h.takes(s.request, 0), draw%2 == 1)}
			}
			return &aimed, true
		}
		return h, false
	}
}

func countFaultsAt(lasts time.Duration) func(*rand.Rand, int, *recoveryHistory) {
	return func(rng *rand.Rand, draw int, h *recoveryHistory) {
		for i := range 1 + draw%3 {
			at := h.passes[3+9*i+rng.IntN(5)].at
			h.countFaults = append(h.countFaults, countFault{from: at, to: at + lasts, age: drawnTime(rng, 2*knownCountLife)})
		}
	}
}

func (u *callersUse) nearTheCeiling(rng *rand.Rand, atOnce bool) {
	inFiveMinutes := int(othersInFiveMinutes * float64(u.limit))
	after := u.hourly[0]
	u.hourly = nil
	for window := range hoursNearTheCeiling {
		evenly := 12 * inFiveMinutes
		if atOnce {
			evenly = 0
		}
		u.hourly = append(u.hourly, evenly)
		began := u.reset(window) - gitHubRateWindow
		full := 10*time.Minute + drawnTime(rng, 45*time.Minute)
		first := u.limit*ceilingOnMain/100 - 12*inFiveMinutes*int(full/time.Second)/3600 - u.timed.sentUntil(began+full) + u.timed.sentUntil(began) - rng.IntN(CIRepairPassesPerHour*CIRepairReadsPerPass)
		u.bursts = append(u.bursts, callersBurst{at: began, requests: max(first, 0)})
		for at := began + drawnTime(rng, 5*time.Minute); atOnce && at < began+gitHubRateWindow; at += 5 * time.Minute {
			u.bursts = append(u.bursts, callersBurst{at: at, requests: inFiveMinutes})
		}
	}
	u.hourly = append(u.hourly, after)
}

func recoveryHistories(recorded []leasedPass) []historyKind {
	kinds := []historyKind{
		{name: "production's passes of seven days", sevenDays: true, passes: func() []leasedPass { return recordedAgain(recorded, 0, 2*len(recorded)) }},
		{name: "passes at any time that the lease allows, cut and repeated", draw: func(rng *rand.Rand, _ int, h *recoveryHistory) {
			h.passes = passesAtAnyTime(rng, 0.06)
		}},
		{name: "other callers up to the whole limit", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			for account := range h.use {
				for kind := range h.use[account] {
					use := &h.use[account][kind]
					use.hourly = make([]int, 6)
					for window := range use.hourly {
						if total := max(rng.IntN(use.limit+1)-use.timed.inAWindow(), 0); (draw+window)%2 == 0 {
							use.hourly[window] = total
						} else {
							for range 2 {
								use.bursts = append(use.bursts, callersBurst{at: use.reset(window) - gitHubRateWindow + drawnTime(rng, gitHubRateWindow), requests: total / 2})
							}
						}
					}
				}
			}
		}},
		{name: "other callers send a burst right after a read that main did not send", aim: aimedAt(false, true)},
		{name: "reads fail at a moment", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			for range 1 + rng.IntN(6) {
				from := h.passes[rng.IntN(drawnPasses/2)].at + drawnTime(rng, 40*time.Second)
				h.faults = append(h.faults, gitHubFault{from: from, to: from + 100*time.Millisecond + drawnTime(rng, 3*time.Second),
					account: rng.IntN(3) - 1, limit: limitKind(rng.IntN(3) - 1), empty: rng.IntN(2) == 0,
					takes: []time.Duration{h.takes(readAlone, 0), slowFailure, gitHubReadTimeout}[rng.IntN(3)]})
			}
		}},
		{name: "a read that main did not send fails", aim: aimedAt(true, false)},
		{name: "a failed read is owed again after its claim", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			if draw == 0 {
				h.refused[5] = h.passes[0].at + 10*time.Minute
				return
			}
			share := []float64{0.001, 0.01, 0.05}[draw%3]
			for i := range h.objects {
				if rng.Float64() < share {
					h.refused[int32(i)] = h.passes[0].at + drawnTime(rng, 2*time.Hour)
				}
			}
		}},
		{name: "the reading of the count fails once", draw: countFaultsAt(5 * time.Second)},
		{name: "the reading of the count fails for a whole pass", draw: countFaultsAt(2 * time.Minute)},
		{name: failsThenFills, aim: aimedAt(true, true)},
		{name: failingMinute, draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			from := h.passes[1+rng.IntN(8)].at + 10*time.Second
			h.faults = []gitHubFault{{from: from, to: from + time.Minute, account: anyAccount, limit: anyLimit, takes: slowFailure}}
		}},
		{name: eighteenthPass, passes: eighteenPassesInTheWindow},
		{name: nearTheCeiling, draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			for account := range h.use {
				for limit := range h.use[account] {
					h.use[account][limit].nearTheCeiling(rng, (draw+account+limit)%2 == 0)
				}
			}
		}},
	}
	return append(kinds, groupHistories()...)
}

type recoveryVerdict struct {
	late         int
	first        string
	longest      time.Duration
	latest       string
	owed         int
	expired      int
	mostInAnHour [2]int
	mostTogether int
	listsForOne  int
	leastOwed    int
	counts       recoveryCounts
}

func (l *lostObjects) objectName(object int32) string {
	o := l.objects[object]
	return fmt.Sprintf("object %d, a %s of %s", object+1, kindsOfObjects[o.kind], "AB"[o.account:o.account+1])
}

func clockTime(at time.Duration) string {
	return at.Round(100 * time.Millisecond).String()
}

func (r *recoveryRun) lastSend(object int32) (last gitHubSend, sent bool) {
	if r.lastAsked[object] < 0 {
		return last, false
	}
	return r.sends[r.lastAsked[object]], true
}

func causeOf(h *recoveryHistory, main, run *recoveryRun, pass int, object int32) string {
	var why []string
	if s, sent := run.lastSend(object); sent {
		what := "failed"
		if h.passes[s.pass].cut != 0 && s.answered == h.passes[s.pass].cut {
			what = "was cut off by the deploy"
		}
		if s.applied {
			what = "did not answer it"
		}
		why = append(why, fmt.Sprintf("the last request for it at %s %s", clockTime(s.at), what))
	}
	c := run.counts
	if c.pastTheCap > 0 {
		why = append(why, fmt.Sprintf("passes that the rule refused after the 17th: %d", c.pastTheCap))
	}
	if c.uncounted > 0 {
		why = append(why, fmt.Sprintf("passes in which the rule did not know GitHub's count: %d", c.uncounted))
	}
	if c.leaseTaken > main.leaseTakenBy(pass) {
		why = append(why, "a pass did not run, because the one before it was still reading")
	}
	if len(run.readAgain) > 0 {
		reread := run.readAgain[0]
		by := "which main never applied"
		if main.applied[reread] <= h.passes[pass].at+reconcileInterval {
			by = "which main had applied"
		}
		why = append(why, fmt.Sprintf("objects asked for a second time: %d, the first %s, %s", len(run.readAgain), h.objectName(reread), by))
	}
	if c.failed+c.cut > 0 {
		for _, s := range run.sends {
			if !s.applied && s.object >= 0 {
				why = append(why, fmt.Sprintf("failed requests: %d, the first at %s for %s", c.failed+c.cut, clockTime(s.at), h.objectName(s.object)))
				break
			}
		}
	}
	if c.atCeiling > 0 {
		why = append(why, fmt.Sprintf("times that a pass met a limit at its stop: %d", c.atCeiling))
	}
	if c.unfinished > 0 {
		why = append(why, fmt.Sprintf("passes that ended with places left: %d", c.unfinished))
	}
	if len(why) == 0 {
		return "the rule sent fewer requests"
	}
	return strings.Join(why, "; ")
}

func (r *recoveryRun) leaseTakenBy(pass int) int {
	taken, servedUntil, busyUntil, sends := 0, time.Duration(0), time.Duration(0), r.sends
	for i := range pass + 1 {
		p := r.history.passes[i]
		if p.at < servedUntil || p.at < busyUntil {
			taken++
			continue
		}
		busyUntil = p.at
		for ; len(sends) > 0 && int(sends[0].pass) == i; sends = sends[1:] {
			busyUntil = max(busyUntil, sends[0].answered)
		}
		if p.cut == 0 {
			servedUntil = p.periodEnds()
		}
	}
	return taken
}

func lateSentence(h *recoveryHistory, main, run *recoveryRun, pass int, object int32) string {
	return fmt.Sprintf("after the pass at %s main had applied %s and the rule had not: %s", clockTime(h.passes[pass].at),
		h.objectName(object), causeOf(h, main, run, pass, object))
}

func compareWithMain(h *recoveryHistory, main *recoveryRun, rule recoveryRule) recoveryVerdict {
	run := newRecoveryRun(h, rule)
	var v recoveryVerdict
	seen := 0
	for i := 0; i < len(h.passes) && !run.done(); i++ {
		run.pass(i)
		for i < len(main.newsAfter) && seen < main.newsAfter[i] {
			object := main.news[seen]
			seen++
			if run.applied[object] != never {
				continue
			}
			if v.late == 0 {
				v.first = lateSentence(h, main, run, i, object)
			}
			v.late++
		}
	}
	latest := int32(-1)
	for _, object := range main.news {
		if deadline := h.deadline(object); main.applied[object] <= deadline && run.applied[object] > deadline {
			v.expired++
		}
		if run.applied[object] == never || run.applied[object]-main.applied[object] <= v.longest {
			continue
		}
		if by := h.delay(object, main.applied[object], run.applied[object]); by > v.longest {
			v.longest, latest = by, object
		}
	}
	if latest >= 0 {
		v.latest = run.sentenceOf(latest, main)
	}
	v.owed, v.counts = h.answered-len(run.news), run.counts
	for _, s := range run.sends {
		if s.object >= 0 && s.request != readAlone && s.request != statusQuery && s.objects < 2 {
			v.listsForOne++
		}
	}
	v.leastOwed = run.leastOwedWhileLossesGoOn()
	if !main.done() {
		v.owed = max(v.owed, 1)
	}
	for account := range h.accounts {
		for kind, sent := range run.sentFor(account) {
			v.mostInAnHour[kind] = max(v.mostInAnHour[kind], mostInAnHour(sent))
		}
		sent := run.sentFor(account)
		together := slices.Concat(sent[restReads], sent[statusReads])
		slices.Sort(together)
		v.mostTogether = max(v.mostTogether, mostInAnHour(together))
	}
	return v
}

func (r *recoveryRun) leastOwedWhileLossesGoOn() int {
	h, least := r.history, len(r.history.objects)
	if h.lostAt == nil {
		return 0
	}
	lost, applied := slices.Clone(h.lostAt), slices.Clone(r.applied)
	slices.Sort(lost)
	slices.Sort(applied)
	for _, p := range h.passes {
		if p.at >= lost[len(lost)-1] {
			break
		}
		owed, _ := slices.BinarySearch(lost, p.at+1)
		gone, _ := slices.BinarySearch(applied, p.at+1)
		least = min(least, owed-gone)
	}
	return least
}

func (h *recoveryHistory) delay(object int32, from, to time.Duration) time.Duration {
	o := h.objects[object]
	fails := []gitHubFault{{from: h.passes[0].at, to: h.refused[object]}}
	for _, f := range h.faults {
		if !f.onlySeveral && f.covers(int(o.account), o.kind.limit()) {
			fails = append(fails, f)
		}
	}
	slices.SortFunc(fails, func(a, b gitHubFault) int { return cmp.Compare(a.from, b.from) })
	delay := to - from
	for _, f := range fails {
		began, ended := max(f.from, from), min(f.to, to)
		if began < ended {
			delay -= ended - began
			from = ended
		}
	}
	return delay
}

func (r *recoveryRun) sentenceOf(object int32, main *recoveryRun) string {
	last, _ := r.lastSend(object)
	return fmt.Sprintf("%s, answered at %s on main and at %s by the rule, whose last request for it left at %s with %d objects", r.history.objectName(object),
		clockTime(main.applied[object]), clockTime(r.applied[object]), clockTime(last.at), last.objects)
}

func (r *recoveryRun) sentFor(account int) (sent [2][]time.Duration) {
	for _, s := range r.sends {
		if int(s.account) == account {
			sent[s.limit] = append(sent[s.limit], s.at)
		}
	}
	return sent
}

func mostInAnHour(sent []time.Duration) (most int) {
	first := 0
	for i := range sent {
		for sent[i]-sent[first] >= time.Hour {
			first++
		}
		most = max(most, i-first+1)
	}
	return most
}

type longestDelay struct {
	by time.Duration
	in string
}

type recoveryRow struct {
	rule, history string
	histories     int
	failed        map[string]int
	runs          map[string]int
	first         string
	most          int
	longest       time.Duration
	latest        string
	unended       int
	expired       int
	mostInAnHour  [2]int
	mostTogether  int
	listsForOne   int
	owedAlways    [lossesOfBGoOn + 1]int
	longestOf     [lossesOfBGoOn + 1]longestDelay
	atTheStop     bool
	mostUsed      [2][2]int
	sinceNamed    sentSinceNamed
	uncountedSend bool
	mostPasses    int
}

func (row *recoveryRow) add(j recoveryJob, v recoveryVerdict) {
	work := owedWorks[j.work].name
	row.histories++
	row.runs[work]++
	row.atTheStop = row.atTheStop || v.counts.atTheStop
	row.sinceNamed.add(v.counts.sinceNamed)
	for account, limits := range v.counts.mostUsed {
		for limit, used := range limits {
			row.mostUsed[account][limit] = max(row.mostUsed[account][limit], used)
		}
	}
	row.uncountedSend = row.uncountedSend || v.counts.uncountedSend
	row.mostPasses = max(row.mostPasses, v.counts.mostPasses)
	row.unended += min(v.owed, 1)
	row.expired += v.expired
	for kind, most := range v.mostInAnHour {
		row.mostInAnHour[kind] = max(row.mostInAnHour[kind], most)
	}
	row.mostTogether = max(row.mostTogether, v.mostTogether)
	row.listsForOne += v.listsForOne
	row.owedAlways[j.work] = max(row.owedAlways[j.work], v.leastOwed)
	if of := &row.longestOf[j.work]; v.longest > of.by {
		*of = longestDelay{by: v.longest, in: fmt.Sprintf("%s, %s: %s", row.history, j, v.latest)}
	}
	if v.longest > row.longest {
		row.longest, row.latest = v.longest, fmt.Sprintf("%s, %s: %s", work, j, v.latest)
	}
	if v.late == 0 {
		return
	}
	if row.first == "" {
		row.first = fmt.Sprintf("%s, %s: %s", work, j, v.first)
	}
	row.failed[work]++
	row.most = max(row.most, v.late)
}

func (row *recoveryRow) lateRuns() (runs int) {
	for _, n := range row.failed {
		runs += n
	}
	return runs
}

func (row *recoveryRow) String() string {
	var where []string
	for _, work := range owedWorks {
		if row.runs[work.name] > 0 {
			where = append(where, fmt.Sprintf("%s: %d of %d", work.name, row.failed[work.name], row.runs[work.name]))
		}
	}
	used, since := row.mostUsed, row.sinceNamed
	share := func(requests int) float64 { return 100 * float64(requests) / float64(max(since.Requests, 1)) }
	return fmt.Sprintf("| %s | %s | %d of %d | %s | %s | %s | %s | %d | %d | %.1f%%, %.1f%%, %.1f%%, %.1f%% | %d, %.1f%%; %d, %.1f%% |", row.rule, row.history, row.lateRuns(), row.histories,
		strings.Join(where, "; "), row.first, clockTime(row.longest), row.latest, row.mostInAnHour[restReads], row.mostInAnHour[statusReads],
		100*float64(used[0][restReads])/gitHubLimit, 100*float64(used[0][statusReads])/graphQLLimitA, 100*float64(used[1][restReads])/gitHubLimit, 100*float64(used[1][statusReads])/graphQLLimitB,
		since.MostByOthers, share(since.AfterOthers), since.MostByEarlierPass, share(since.AfterEarlierPasses))
}

func seededFor(kind, work, draw int) *rand.Rand {
	return rand.New(rand.NewPCG(recoverySeed, uint64(kind)<<40|uint64(work)<<32|uint64(draw)))
}

type recoveryJob struct{ kind, work, draw int }

func (j recoveryJob) String() string {
	return fmt.Sprintf("seed %d, kind %d, work %d, draw %d", recoverySeed, j.kind, j.work, j.draw)
}

func recoveryJobs(kinds []historyKind, draws int) (jobs []recoveryJob) {
	for k, kind := range kinds {
		works, of := kind.works, 4*draws
		if works == nil {
			works = []int{outageSlice, eachAlone, statusesAlone, mixedWork, outageSliceOfBoth, eachAloneOfBoth, statusesOfBoth, mixedWorkOfBoth, lossesGoOn, lossesOfBGoOn}
		}
		if kind.passes != nil && !kind.sevenDays {
			of = draws
		}
		if kind.sevenDays {
			of = 2 * min(draws, 2)
		}
		for _, w := range works {
			for d := range of {
				jobs = append(jobs, recoveryJob{k, w, d})
			}
		}
	}
	return jobs
}

var lostShares = []float64{1, 0.5, 0.1, 0.02}

func (j recoveryJob) history(outage *lostObjects, kind historyKind, recorded []leasedPass) *recoveryHistory {
	rng := seededFor(j.kind, j.work, j.draw)
	passes, clock := []leasedPass(nil), time.Duration(0)
	if kind.passes == nil {
		passes, clock = passesOfProduction(rng, recorded)
	} else {
		passes = kind.passes()
	}
	if kind.passes != nil && !kind.sevenDays {
		clock = drawnTime(seededFor(200+j.kind, j.work, j.draw), recordedPassesLast)
	}
	most := owedAtTheStart
	if kind.sevenDays {
		most = objectsPerPass * len(recorded)
	}
	shares := j.draw / 2
	if kind.sevenDays {
		shares = j.draw
	}
	work := owedWorks[j.work]
	if work.losesOn {
		most = roundsOfLosses * mostOwedAlone
	}
	h := work.history(outage, rng, passes, most, []float64{0.125, 0.5}[j.draw%2], lostShares[shares%len(lostShares)])
	for alone := h.mostAlone(); alone > mostOwedAlone && !work.losesOn; alone = h.mostAlone() {
		most = most * mostOwedAlone / alone
		h = work.history(outage, rng, passes, most, []float64{0.125, 0.5}[j.draw%2], lostShares[shares%len(lostShares)])
	}
	if j.draw%4 >= 2 {
		h.slower = 0.5 + 1.5*rng.Float64()
	}
	h.recorded, h.clock, h.drawn = recorded, clock, uint64(j.kind)<<40|uint64(j.work)<<32|uint64(j.draw)
	if kind.draw != nil {
		kind.draw(rng, j.draw, h)
	}
	if work.losesOn {
		h.loseOn(theRule(), mostOwedAlone)
	}
	return h
}

func eachInParallel(n int, do func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

func compareRecoveryRules(outage *lostObjects, kinds []historyKind, recorded []leasedPass, rules []recoveryRule, draws int) [][]*recoveryRow {
	rows := make([][]*recoveryRow, len(rules))
	for i, rule := range rules {
		for _, kind := range kinds {
			rows[i] = append(rows[i], &recoveryRow{rule: rule.String(), history: kind.name, failed: map[string]int{}, runs: map[string]int{}})
		}
	}
	type compared struct {
		found   bool
		verdict recoveryVerdict
	}
	jobs := recoveryJobs(kinds, draws)
	results := make([][]compared, len(jobs))
	eachInParallel(len(jobs), func(i int) {
		j, kind := jobs[i], kinds[jobs[i].kind]
		h := j.history(outage, kind, recorded)
		main := runRule(h, mainRule())
		for _, rule := range rules {
			if kind.aim == nil {
				results[i] = append(results[i], compared{true, compareWithMain(h, main, rule)})
				continue
			}
			aimed, found := kind.aim(j.draw, h, main, rule)
			c := compared{found: found}
			if found && owedWorks[j.work].losesOn {
				aimed.loseOn(theRule(), mostOwedAlone)
			}
			if found {
				c.verdict = compareWithMain(aimed, runRule(aimed, mainRule()), rule)
			}
			results[i] = append(results[i], c)
		}
	})
	for i, of := range results {
		for rule, c := range of {
			if c.found {
				rows[rule][jobs[i].kind].add(jobs[i], c.verdict)
			}
		}
	}
	return rows
}

// Runs the rule of the recovery beside main on the same histories and prints a table. main reads one
// object after the other in the order of the receipts, one hundred a pass for all installations, and
// never reads an object again whose read failed. An object counts at its answer, on both sides. A
// request takes as long as the measured ones did (measuredTimes), in half of the draws half to twice
// as long, and a failed one what its history says. A history runs on until nothing is owed. A status
// that GitHub never answers is left out, because main never applies it either.
//
// Four kinds of work are owed, for one and for two installations: parts of the outage of
// testdata/repair_outage.txt, of which a drawn share is lost; REST objects each alone on its head;
// statuses; and all three mixed. A fifth has ranges of loss of two statuses and two REST objects, which
// no query may mix. All of it is owed before the first pass: owedAtTheStart objects in a drawn history,
// and objectsPerPass for each pass in production's passes of seven days. In a sixth the REST objects
// that are alone go on being lost, after each pass as many as it answered, for A and for B.
//
// The needs take NeedReadsPerPass places in each pass while a lost object is owed. An object that
// neither a list nor a query answers together with another one takes a request of its own, and of those
// main reads more in a pass than the rule. So no drawn history lets an installation owe more than
// mostOwedAlone of them at any moment: one that does is drawn again with fewer objects. That is the
// largest number, in steps of 100, at which none of these histories was more than 5 hours 30 minutes
// late. The whole outage owes more of them, among many objects that share a request. The histories of
// the sixth kind of work owe that number at the start of each pass while objects go on being lost, and
// the test fails if none does for one of the two installations.
//
// main knows GitHub's count at each moment, and a pass of the rule what testdata/repair_counts.txt
// records: GitHub's answers name one of two counts of a limit, and only the higher one is right. Where
// the reading of the pass named the lower one, the pass knows the count that an answer to another caller
// named at most knownCountLife ago, and its own requests since then. A limit without such a count stops
// its own reads alone. The answers to the recovery itself then never name the higher count.
//
// In the whole outage of TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot an object may be
// applied at most latestInTheOutage after main, or latestWithTheCount where each pass knows the count,
// and in every other history at most latestAfterMain. Dispatch comes back at two moments, or with
// CI_REPAIR_HISTORIES above 1 at the start of each recorded pass. No receipt may expire whose object
// main read in time, and in the outage none at all, even where no other caller's answer names the count.
//
// The passes run in the processes that TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot
// names, and a process knows only the lists of runs that it read itself. A job that is alone on its head
// has its first receipt after its run's last change.
//
// Every request is judged in every history, whatever the other callers send. The count that its pass
// knows may be at most knownCountLife old and, with the requests of the pass since then, under
// countStopsAt percent of the limit. GitHub's own count must be under that line too, but for what others
// have sent since the known count was named: the other callers, and the recovery's passes before this
// one, which can run in another process. The table has these two apart, and the highest count of GitHub
// when a request left. They fail nothing. One kind of history brings each limit to 60% in each of the
// first hoursNearTheCeiling hours, while the other callers use othersInFiveMinutes of it in each 5
// minutes, spread evenly or all at once. No hour may hold more than CIRepairPassesPerHour hundreds.
//
// Two controls must be late: single reads of the same outage, and a rule that never sends the objects of
// a failed query or list alone. In the whole outage a pass that publishes at most 3 MB must be late too
// at one of the starts, and one that stops both limits where it does not know the count of one must let
// receipts expire. A stop at 60% and a count of any age must be caught, and a count that is good for 1
// minute must leave at least twice as many passes without one.
//
// Three more must be caught: a rule that asks for a list where one lost object is owed on it, one that
// drops the statuses of a failed query, and six reads side by side. For the last one every read fails in
// the first minute of the drain. Six readers then fail more objects than main loses, and these wait for
// the end of their claims, while main has read them.
//
// The histories are samples with a fixed seed and no proof for a history that was not drawn. The table
// names the draw of each longest delay. CI_REPAIR_HISTORIES multiplies their number.
func TestNoObjectIsReadLaterThanOnMain(t *testing.T) {
	t.Parallel()
	recorded, draws, outage := productionPasses(t), recoveryDraws(t), outageOf(t, 1)
	kinds := recoveryHistories(recorded)
	kindNamed := func(name string) int {
		return slices.IndexFunc(kinds, func(k historyKind) bool { return k.name == name })
	}
	controls := []recoveryRule{singleReads(), neverAlone(theRule())}
	rows := compareRecoveryRules(outage, kinds, recorded, append([]recoveryRule{theRule()}, controls...), draws)
	judged := rows[0]
	var table strings.Builder
	table.WriteString("\n| Rule | History | Late histories | Where | First late object | Longest after main | In which history | Most REST requests in an hour | Most GraphQL requests in an hour | Most used when a request left: A REST, A GraphQL, B REST, B GraphQL | Sent since the known count was named: most by other callers, before how many requests; most by earlier passes, before how many |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, of := range rows {
		for _, row := range of {
			fmt.Fprintln(&table, row)
			if row.atTheStop {
				t.Errorf("%s, %s: a request of the repair left while the count that its pass knew was at %d%% of the limit", row.rule, row.history, countStopsAt)
			}
			if row.uncountedSend {
				t.Errorf("%s, %s: a request of the repair left while the pass knew no count of the last %s", row.rule, row.history, knownCountLife)
			}
		}
	}
	t.Log(table.String())
	for k, row := range judged {
		if row.listsForOne > 0 {
			t.Errorf("%s: %d lists went out for one lost object", row.history, row.listsForOne)
		}
		if row.histories == 0 {
			t.Errorf("no history was drawn of the kind %s", row.history)
		}
		if row.unended > 0 {
			t.Errorf("%s: %d of %d histories ended with objects owed", row.history, row.unended, row.histories)
		}
		if row.expired > 0 {
			t.Errorf("%s: %d objects expired that main read in time", row.history, row.expired)
		}
		if row.mostPasses > CIRepairPassesPerHour || kinds[k].name == eighteenthPass && row.mostPasses < CIRepairPassesPerHour {
			t.Errorf("%s: %d passes within 65 minutes sent requests, and the rule allows %d", row.history, row.mostPasses, CIRepairPassesPerHour)
		}
		if row.mostTogether > CIRepairPassesPerHour*CIRepairReadsPerPass || row.mostInAnHour[statusReads] > mostGraphQLInAnHour {
			t.Errorf("%s: %d requests in an hour, %d of them GraphQL, want at most %d and %d", row.history,
				row.mostTogether, row.mostInAnHour[statusReads], CIRepairPassesPerHour*CIRepairReadsPerPass, mostGraphQLInAnHour)
		}
	}
	for work, owed := range owedWorks {
		t.Run("the rule/"+owed.name, func(t *testing.T) {
			t.Parallel()
			longest, histories, owedAlways := longestDelay{}, 0, 0
			for _, row := range judged {
				histories, owedAlways = histories+row.runs[owed.name], max(owedAlways, row.owedAlways[work])
				if row.longestOf[work].by > longest.by {
					longest = row.longestOf[work]
				}
			}
			t.Logf("%d histories: an object is applied at most %s after main. The history: %s", histories, longest.by, longest.in)
			if owed.losesOn && owedAlways < mostOwedAlone {
				t.Errorf("while objects go on being lost, no history owes more than %d objects at every moment, want one that owes %d", owedAlways, mostOwedAlone)
			}
			if longest.by > latestAfterMain {
				t.Errorf("the longest delay is %s, over the limit of %s", longest.by, latestAfterMain)
			}
		})
	}
	t.Run("the rule/the whole outage", func(t *testing.T) {
		t.Parallel()
		starts := outageStarts(0)
		if draws > 1 {
			starts = append(everyTwelveHours(), everyPass(recorded)...)
		}
		for _, known := range []struct {
			what   string
			always bool
			latest time.Duration
		}{{"the count as recorded", false, latestInTheOutage}, {"the count always known", true, latestWithTheCount}} {
			verdicts := make([]recoveryVerdict, len(starts))
			eachInParallel(len(starts), func(i int) {
				h := outageHistory(outage, recorded, starts[i].resume, starts[i].into, servingLoad)
				h.passes = slices.DeleteFunc(h.passes, func(p leasedPass) bool { return p.at > oldestHasLeft+outageLasted })
				if known.always {
					h.recorded = nil
				}
				verdicts[i] = compareWithMain(h, runRule(h, mainRule()), theRule())
			})
			latest := 0
			for i, v := range verdicts {
				if v.longest > verdicts[latest].longest {
					latest = i
				}
				if v.longest > known.latest || v.expired > 0 {
					t.Errorf("%s, resumed %s into the passes: the longest delay is %s, over the limit of %s, or %d objects expired that main read in time",
						known.what, starts[i].resume, v.longest, known.latest, v.expired)
				}
			}
			t.Logf("%s, %d starts: an object is applied at most %s after main, resumed %s into the passes. %s",
				known.what, len(starts), verdicts[latest].longest, starts[latest].resume, verdicts[latest].latest)
		}
	})
	t.Run("main/one hundred in a pass for both installations", func(t *testing.T) {
		t.Parallel()
		h := owedWorks[eachAloneOfBoth].history(outage, seededFor(103, 0, 0), passesTenSecondsIntoEachLease(), owedAtTheStart, 0.5, 1)
		main := runRule(h, mainRule())
		sent := map[int32]int{}
		for _, s := range main.sends {
			sent[s.pass]++
		}
		for pass := range main.newsAfter[:len(main.newsAfter)-1] {
			if n := sent[int32(pass)]; n != mainReadsPerPass && n != mainReadsPerPass-1 {
				t.Fatalf("main sent %d requests in pass %d, want %d, or one fewer beside a redirect", n, pass+1, mainReadsPerPass)
			}
		}
	})
	for i, c := range []struct {
		name      string
		work      int
		histories []string
	}{
		{"single reads of a part of the outage", outageSlice, []string{kinds[0].name}},
		{"the statuses of a failed query are never sent alone", statusesAlone, []string{firstBatchFails}},
		{"the objects of a failed list are never sent alone", outageSlice, []string{listsFail}},
	} {
		t.Run("control/"+c.name, func(t *testing.T) {
			t.Parallel()
			rule, late, runs := 1+min(i, len(controls)-1), 0, 0
			for _, name := range c.histories {
				row := rows[rule][kindNamed(name)]
				late, runs = late+row.failed[owedWorks[c.work].name], runs+row.runs[owedWorks[c.work].name]
			}
			if late == 0 {
				t.Errorf("%s is never late in %d histories: the model cannot show this failure", rows[rule][0].rule, runs)
			}
		})
	}
	t.Run("control/six reads side by side in a failing minute", func(t *testing.T) {
		t.Parallel()
		h := owedWorks[outageSlice].history(outage, seededFor(104, 0, 0), passesTenSecondsIntoEachLease(), owedAtTheStart, 0, 1)
		for i := range h.heads {
			h.heads[i].open = false
		}
		h.sort()
		h.faults = []gitHubFault{{from: h.passes[0].at, to: h.passes[0].at + time.Minute, account: anyAccount, limit: anyLimit, takes: slowFailure}}
		main := runRule(h, mainRule())
		one, six := compareWithMain(h, main, theRule()), compareWithMain(h, main, sixReaders(theRule()))
		t.Logf("an object is applied at most %s after main with one reader, and %s with six", one.longest, six.longest)
		if held := CIRepairClaimLease - reconcileInterval; one.longest >= held || six.longest < held {
			t.Errorf("want over %s with six readers, whose failed reads wait for the end of their claims, and less with one", held)
		}
	})
	t.Run("control/a limit of 3 MB in a pass", func(t *testing.T) {
		t.Parallel()
		longest := make([]time.Duration, len(everyTwelveHours()))
		eachInParallel(len(longest), func(i int) {
			h := outageHistory(outage, recorded, everyTwelveHours()[i].resume, everyTwelveHours()[i].into, servingLoad)
			h.recorded = nil
			longest[i] = compareWithMain(h, runRule(h, mainRule()), withMostPublished(theRule(), 3_000_000)).longest
		})
		if slices.Max(longest) <= latestWithTheCount {
			t.Errorf("in the whole outage an object is applied at most %s after main, want over %s: the model cannot show a limit that is too small", slices.Max(longest), latestWithTheCount)
		}
	})
	near := kindNamed(nearTheCeiling)
	t.Run("control/a stop at 60%", func(t *testing.T) {
		t.Parallel()
		rule := withCountRule(theRule(), "a stop at 60%", func(c *countRule) { c.stopsAt = ceilingOnMain })
		if row := compareRecoveryRules(outage, kinds[near:near+1], recorded, []recoveryRule{rule}, 1)[0][0]; !row.atTheStop {
			t.Errorf("no request in %d histories leaves at %d%% of a limit: the model cannot show a stop that is too high", row.histories, countStopsAt)
		}
	})
	t.Run("control/a count of any age", func(t *testing.T) {
		t.Parallel()
		rule := withCountRule(theRule(), "a count of any age", func(c *countRule) { c.life = never })
		if row := compareRecoveryRules(outage, kinds[near:near+1], recorded, []recoveryRule{rule}, 1)[0][0]; !row.uncountedSend {
			t.Errorf("no request in %d histories leaves under a count that is %s old: the model cannot show a count that is too old", row.histories, knownCountLife)
		}
	})
	t.Run("the rule/the whole outage, and no other caller's answer names the count", func(t *testing.T) {
		t.Parallel()
		h := outageHistory(outage, recorded, 0, 0, servingLoad)
		h.noOrdinaryAnswer = true
		both := withCountRule(theRule(), "an unknown count stops both limits", func(c *countRule) { c.stopsBothLimits = true })
		ours, control := drainOutage(h, theRule()), drainOutage(h, both)
		if ours.late != "" || !ours.done {
			t.Errorf("the rule is late: %s", ours.late)
		}
		if control.late == "" {
			t.Errorf("control: %s answered every object in time: the model cannot show what a stop of both limits costs", both)
		}
	})
	t.Run("control/a count is good for 1 minute", func(t *testing.T) {
		t.Parallel()
		h := outageHistory(outage, recorded, 0, 0, servingLoad)
		short := withCountRule(theRule(), "a count is good for 1 minute", func(c *countRule) { c.life = CIRepairQuotaAskAfter })
		ours, control := runRule(h, theRule()).counts.uncounted, runRule(h, short).counts.uncounted
		if t.Logf("passes that meet an unknown count: %d, and %d where a count is good for 1 minute", ours, control); 2*ours > control {
			t.Error("want at least twice as many with 1 minute")
		}
	})
	for _, c := range []struct {
		rule    recoveryRule
		history string
		caught  func(*recoveryRow) int
	}{
		{listsForOne(theRule()), failingMinute, func(row *recoveryRow) int { return row.listsForOne }},
		{dropsAFailedQuery(theRule()), firstBatchFails, func(row *recoveryRow) int { return row.unended }},
	} {
		t.Run("control/"+c.rule.String(), func(t *testing.T) {
			t.Parallel()
			kind := kindNamed(c.history)
			row := compareRecoveryRules(outage, kinds[kind:kind+1], recorded, []recoveryRule{c.rule}, 1)[0][0]
			if c.caught(row) == 0 {
				t.Errorf("nothing in %d histories shows what this rule does wrong", row.histories)
			}
		})
	}
}
