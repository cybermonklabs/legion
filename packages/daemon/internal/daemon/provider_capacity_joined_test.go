package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	jcIssues     = 10
	jcAdmitted   = 7
	jcReporters  = 3
	jcRate       = 8
	jcInterval   = 7500 * time.Millisecond
	jcTrip       = 2 * jcInterval
	jcPeriod     = 30 * time.Second
	jcLastReport = jcTrip + 4*jcPeriod
	jcUntil      = jcLastReport + 2*time.Minute
	jcWindow     = 6 * time.Minute
	jcBound      = 15 * time.Second
	jcQuiet      = 400 * time.Millisecond

	jcRetried    = `{"type":"system","subtype":"api_retry","attempt":%d,"max_retries":10,"retry_delay_ms":500,"error_status":529,"error":"overloaded"}`
	jcConnection = `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","result":"API Error: Connection error.","total_cost_usd":0}`
	jcOverloaded = `{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"terminal_reason":"api_error","result":"API Error: 529 Overloaded","total_cost_usd":0}`
)

type jcSample struct{ starts, waiting, active int }

type jcRun struct {
	starts     [6]int
	admissions [6]int
	samples    map[time.Duration]jcSample
	turns      [jcReporters]int
	peakActive int
}

func TestProviderCapacityHoldJoinedScenario(t *testing.T) {
	origin := time.Now().Add(-8 * time.Minute).Truncate(time.Minute)
	legion := buildLegion(t)
	var baseline, refused *jcRun
	t.Run("stories", func(t *testing.T) {
		t.Run("six_minutes_without_refusals", func(t *testing.T) {
			t.Parallel()
			baseline = jcTenIssues(t, origin, false, legion)
		})
		t.Run("six_minutes_with_refusals", func(t *testing.T) {
			t.Parallel()
			refused = jcTenIssues(t, origin, true, legion)
		})
		for _, tc := range []struct {
			name  string
			rate  int
			from  []int
			holds bool
		}{
			{name: "two_reports", rate: jcRate, from: []int{0, 1}},
			{name: "three_from_one_claim", rate: jcRate, from: []int{0, 0, 0}},
			{name: "three_from_two_claims", rate: jcRate, from: []int{0, 1, 0}, holds: true},
			{name: "pacing_off", from: []int{0, 1, 0}},
		} {
			t.Run("report_thresholds_at_one_instant_"+tc.name, func(t *testing.T) {
				t.Parallel()
				jcThreshold(t, origin, tc.rate, tc.from, tc.holds)
			})
		}
		t.Run("restart_during_a_hold", func(t *testing.T) {
			t.Parallel()
			jcRestart(t, origin, legion)
		})
		t.Run("one_log_line_for_each_extension", func(t *testing.T) {
			t.Parallel()
			jcExtensionLog(t, origin)
		})
	})
	t.Run("the_two_runs_side_by_side", func(t *testing.T) { jcCompare(t, baseline, refused) })
}

func jcTenIssues(t *testing.T, origin time.Time, refuse bool, legion string) *jcRun {
	t.Helper()
	r := jcRig(t, origin, jcIssues, jcRate)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	keys := make([]string, jcIssues)
	for i := range keys {
		keys[i] = r.key(i + 1)
		r.board.show(keys[i], "todo")
		if i >= jcAdmitted {
			r.board.block(keys[i], []string{blocker})
		}
	}
	connect := providerCapacityLaunchers(t, r, keys)()
	controller := claim.ControllerToken(r.project)
	jcControllerStarts(t, r, controller, 0, 0, "the controller's first start at boot")
	testwait.Eventually(t, "ten roots recorded, seven of them admitted and six paced wakes waiting", r.d.stateMeets(func(s api.State) bool {
		for _, key := range keys {
			if _, found := s.Issues[key]; !found {
				return false
			}
		}
		return len(s.Admission.Active) == jcAdmitted && len(s.WakesWaiting) == jcAdmitted-1
	}))
	run := &jcRun{samples: map[time.Duration]jcSample{}}
	sample := func(at time.Duration) {
		s := r.d.state()
		run.samples[at] = jcSample{starts: len(jcStarts(r, keys)), waiting: len(s.WakesWaiting), active: len(s.Admission.Active)}
		run.peakActive = max(run.peakActive, len(s.Admission.Active))
	}
	for i := range jcReporters {
		jcAt(r, time.Duration(i)*jcInterval)
		if got := len(jcAwaitStarts(t, r, keys, i+1, fmt.Sprintf("BOOT-WAVE: start %d of the boot wave", i+1))); got != i+1 {
			t.Fatalf("BOOT-WAVE: %d starts at +%s, want %d", got, time.Duration(i)*jcInterval, i+1)
		}
	}
	var workers [jcReporters]*capacityLiveLauncher
	for i, launch := range jcStarts(r, keys)[:jcReporters] {
		workers[i] = connect(launch.claim, i)
	}
	a, b, c := workers[0], workers[1], workers[2]
	a.start(1)
	b.start(1)
	claude := jcAdapter(t, b)
	code := func(status int) int {
		if refuse {
			return status
		}
		return 0
	}

	var hold *capacityLiveHold
	var tail claim.Token
	if refuse {
		replay := a.end(1, 429)
		a.start(2)
		claude.turn(1, 2, jcConnection)
		b.start(2)
		claude.turn(2, 10, jcOverloaded)
		b.start(3)
		jcNoHold(t, r, "INTERNAL-RETRY-FREE", "two failed turns of two claims and a turn that Claude Code retried on HTTP 529 before it failed for another cause")
		a.sendEnd(replay)
		a.checkSaved(replay)
		jcNoHold(t, r, "REPLAY-FREE", "the end of "+a.turn(1)+" of "+string(a.token)+" sent a second time")
		a.end(2, 429)
		a.start(3)
		at := r.origin.Add(jcTrip)
		hold = jcHold(t, r, "REPORTS-REACH-PACER", "three failed turns of two claims within one minute")
		want := []capacityLiveRefusal{
			{Claim: string(a.token), Status: 429, At: at}, {Claim: string(b.token), Status: 529, At: at}, {Claim: string(a.token), Status: 429, At: at},
		}
		if !hold.Until.Equal(at.Add(2*time.Minute)) || !sameCapacityLiveCause(hold.Cause, want) || hold.HeldWakes != jcAdmitted-jcReporters {
			t.Fatalf("REPORTS-REACH-PACER: the hold reads %+v; want it until %s, caused by %+v, with the %d started-not-yet wakes held",
				hold, at.Add(2*time.Minute), want, jcAdmitted-jcReporters)
		}
	} else {
		a.end(1, 0)
		a.start(2)
		claude.turn(1, 0, `{"type":"result","subtype":"success","is_error":false,"result":"done","total_cost_usd":0}`)
		b.start(2)
		b.end(2, 0)
		b.start(3)
		a.end(2, 0)
		a.start(3)
	}
	unblockCapacityLiveIssues(t, r, blocker, keys[jcAdmitted:])
	if refuse {
		jcAwaitHold(t, r, "HOLD-QUIET", "the three roots freed during the hold are held back from admission", func(h *capacityLiveHold) bool {
			return h.HeldAdmissions == jcIssues-jcAdmitted
		})
	} else {
		jcAwaitState(t, r, "BOOT-WAVE", "the three freed roots admitted at once with no hold", func(s api.State) bool {
			return len(s.Admission.Active) == jcIssues && len(s.WakesWaiting) == jcIssues-jcReporters
		})
	}
	pacedAtTrip := jcPacedLines(t, r)

	round := func(q int) {
		if q == 2 {
			c.end(1, code(529))
			c.start(2)
			if refuse {
				at := r.clock.Now()
				h := jcHold(t, r, "EARLY-END-KEPT", "the hold after the end "+string(c.token)+" sent before it told any turn")
				early := capacityLiveRefusal{Claim: string(c.token), Status: 529, At: at}
				if !h.Until.Equal(at.Add(2*time.Minute)) || !slices.ContainsFunc(h.Cause, func(got capacityLiveRefusal) bool {
					return sameCapacityLiveCause([]capacityLiveRefusal{got}, []capacityLiveRefusal{early})
				}) {
					t.Fatalf("EARLY-END-KEPT: after the end of %s that came before the launcher told its turn, the hold reads %+v; want it until %s with %+v among its cause",
						c.token, h, at.Add(2*time.Minute), early)
				}
			}
		} else {
			c.end(q-1, code(429))
			c.start(q)
		}
		a.end(q+1, code(429))
		a.start(q + 2)
		b.end(q+1, code(529))
		b.start(q + 2)
	}

	if !refuse {
		events := map[time.Duration]bool{}
		for k := jcReporters; k < jcIssues; k++ {
			events[time.Duration(k)*jcInterval] = true
		}
		for q := 2; q <= 5; q++ {
			events[jcTrip+time.Duration(q-1)*jcPeriod] = true
		}
		for _, at := range []time.Duration{time.Minute, 4 * time.Minute, 5 * time.Minute} {
			events[at] = true
		}
		instants := slices.Sorted(func(yield func(time.Duration) bool) {
			for at := range events {
				if !yield(at) {
					return
				}
			}
		})
		for _, at := range instants {
			jcAt(r, at)
			if k := int(at / jcInterval); at%jcInterval == 0 && k >= jcReporters && k < jcIssues {
				jcAwaitStarts(t, r, keys, k+1, fmt.Sprintf("BOOT-WAVE: start %d at +%s", k+1, at))
			}
			if q := int((at-jcTrip)/jcPeriod) + 1; at > jcTrip && (at-jcTrip)%jcPeriod == 0 && q <= 5 {
				round(q)
			}
			if at == time.Minute || at == 4*time.Minute || at == 5*time.Minute {
				sample(at)
			}
		}
	} else {
		firstUntil := r.origin.Add(jcTrip + 2*time.Minute)
		for q := 2; q <= 5; q++ {
			at := jcTrip + time.Duration(q-1)*jcPeriod
			jcAt(r, at)
			previous := r.origin.Add(at - jcPeriod + 2*time.Minute)
			tag := "EXTENSION-HOLDS"
			if r.clock.Now().Equal(firstUntil) {
				tag += ": the first deadline " + firstUntil.String() + " came"
			}
			jcStaysHeld(t, r, keys, tag, previous, len(jcStarts(r, keys)))
			round(q)
			hold = jcAwaitHold(t, r, "EXTENSION-HOLDS", fmt.Sprintf("the qualifying reports at +%s move the deadline to +%s", at, at+2*time.Minute), func(h *capacityLiveHold) bool {
				return h.Until.Equal(r.origin.Add(at + 2*time.Minute))
			})
			if q == 2 {
				tail = jcExemptions(t, r, keys, controller, legion)
				jcAt(r, time.Minute)
				sample(time.Minute)
			}
		}
		jcAt(r, 4*time.Minute)
		sample(4 * time.Minute)
		jcAt(r, jcUntil-time.Microsecond)
		hold = jcCheckHold(t, r, "EXTENSION-HOLDS", "just before the deadline that the last qualifying report set", r.origin.Add(jcUntil), jcAdmitted-jcReporters-1, jcIssues-jcAdmitted)
		if starts, slots := len(jcStarts(r, keys)), len(capacityLiveSlots(t, r, keys)); starts != jcReporters+1 || slots != jcAdmitted {
			t.Fatalf("HOLD-QUIET: just before the deadline %d starts and %d admissions; want the %d started before the hold plus the operator's one, and %d admissions",
				starts, slots, jcReporters, jcAdmitted)
		}
		if paced := jcPacedLines(t, r); paced != pacedAtTrip {
			t.Fatalf("HOLD-QUIET: %d paced wake lines during the hold, want none beyond the %d written before it", paced-pacedAtTrip, pacedAtTrip)
		}
		if ended := capacityLiveLines(t, r, capacityHoldEndedLine); len(ended) != 0 {
			t.Fatalf("HOLD-LOG: the hold's end was logged before its deadline: %v", ended)
		}
		for i, worker := range workers {
			if !worker.working(run.finalTurn(i)) {
				t.Fatalf("TURNS-GO-ON: %s no longer runs %s near the end of the hold", worker.token, worker.turn(run.finalTurn(i)))
			}
		}
		jcAt(r, jcUntil)
		jcAwaitStarts(t, r, keys, jcReporters+2, "PACED-RESUME: the first paced start at the deadline "+r.clock.Now().String())
		if testwait.Holds(jcQuiet, testwait.Poll, func() bool { return len(jcStarts(r, keys)) > jcReporters+2 }) {
			t.Fatalf("PACED-RESUME: %d starts at the hold's deadline; want one, the rest one interval apart", len(jcStarts(r, keys))-jcReporters-1)
		}
		jcNoHold(t, r, "PACED-RESUME", "the extended deadline")
		jcAwaitState(t, r, "PACED-RESUME", "all ten roots admitted at the deadline with five wakes waiting their turns", func(s api.State) bool {
			return len(s.Admission.Active) == jcIssues && len(s.WakesWaiting) == jcIssues-jcReporters-2
		})
		for k := 1; k < jcIssues-jcReporters-1; k++ {
			at := jcUntil + time.Duration(k)*jcInterval
			jcAt(r, at-time.Microsecond)
			if got := len(jcStarts(r, keys)); got != jcReporters+1+k {
				t.Fatalf("PACED-RESUME: %d starts just before +%s; want %d, one each interval from the deadline", got, at, jcReporters+1+k)
			}
			jcAt(r, at)
			jcAwaitStarts(t, r, keys, jcReporters+2+k, fmt.Sprintf("PACED-RESUME: start %d at +%s", jcReporters+2+k, at))
		}
		jcAt(r, 5*time.Minute)
		sample(5 * time.Minute)
	}

	jcAt(r, jcWindow)
	jcNoHold(t, r, "PACED-RESUME", "the six-minute window")
	for i, worker := range workers {
		run.turns[i] = run.finalTurn(i)
		if !worker.working(run.turns[i]) {
			t.Fatalf("TURNS-GO-ON: %s does not run %s at the end of the window", worker.token, worker.turn(run.turns[i]))
		}
	}
	starts := jcStarts(r, keys)
	if len(starts) != jcIssues {
		t.Fatalf("BOOT-WAVE: %d starts of the ten roots' architects in six minutes, want ten", len(starts))
	}
	seen := map[claim.Token]bool{}
	for i, launch := range starts {
		offset := time.Duration(i) * jcInterval
		switch {
		case refuse && i == jcReporters:
			if launch.claim != tail {
				t.Fatalf("PERSON-ASK-UNPACED: start %d is of %s, want the operator's retry of %s", i+1, launch.claim, tail)
			}
			offset = jcTrip + jcPeriod
		case refuse && i > jcReporters:
			offset = jcUntil + time.Duration(i-jcReporters-1)*jcInterval
		}
		if !launch.at.Equal(r.origin.Add(offset)) || launch.resumed || seen[launch.claim] {
			t.Fatalf("PACED-RESUME: start %d is %+v; want a first start of a distinct architect at +%s", i+1, launch, offset)
		}
		seen[launch.claim] = true
		run.starts[int(launch.at.Sub(r.origin)/time.Minute)]++
	}
	for key, at := range capacityLiveSlots(t, r, keys) {
		offset := at.Sub(r.origin)
		if offset < 0 || offset >= jcWindow {
			t.Fatalf("HOLD-QUIET: %s was admitted at +%s, outside the window", key, offset)
		}
		if refuse && slices.Index(keys, key) >= jcAdmitted && !at.Equal(r.origin.Add(jcUntil)) {
			t.Fatalf("HOLD-QUIET: %s, freed during the hold, was admitted at +%s; want the deadline +%s", key, offset, jcUntil)
		}
		run.admissions[int(offset/time.Minute)]++
	}
	began, ended := capacityLiveLines(t, r, capacityHoldBeganLine), capacityLiveLines(t, r, capacityHoldEndedLine)
	if !refuse {
		if len(began) != 0 || len(ended) != 0 {
			t.Fatalf("HOLD-LOG: with no refusal the log holds hold lines %v and %v", began, ended)
		}
		return run
	}
	if len(began) != 1 || !capacityLiveTime(t, began[0]["until"]).Equal(r.origin.Add(jcTrip+2*time.Minute)) || began[0]["refusals"] == nil {
		t.Fatalf("HOLD-LOG: the log holds the beginnings %v; want one, naming the first deadline +%s and its refusals", began, jcTrip+2*time.Minute)
	}
	if len(ended) != 1 || ended[0]["cause"] != "deadline" {
		t.Fatalf("HOLD-LOG: the log holds the ends %v; want one, with the cause deadline", ended)
	}
	return run
}

func (run *jcRun) finalTurn(reporter int) int {
	return [jcReporters]int{7, 7, 5}[reporter]
}

func jcExemptions(t *testing.T, r *pacingLive, keys []string, controller claim.Token, legion string) claim.Token {
	t.Helper()
	now := r.clock.Now()
	before := readCapacityLiveHold(t, r)
	if before == nil {
		t.Fatal("HOLD-QUIET: no hold is in effect when the exempt requests come")
	}
	waiting := jcWaiting(r)
	starts := len(jcStarts(r, keys))
	m, ok := r.supervisor().Machine(controller)
	if !ok || m.Claim().Locator == nil {
		t.Fatalf("CONTROLLER-UNPACED: the controller %s has no launched process to lose", controller)
	}
	launches, lines := r.rt.launchesOf(controller), len(jcWakeLines(t, r, controller))
	r.rt.fake().Emit(runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Gone, At: now, Displaced: true, Detail: "the node drained"})
	jcControllerStarts(t, r, controller, launches, lines, "the controller's start again during the hold")
	jcSameQueue(t, r, keys, "CONTROLLER-UNPACED", "the controller started again", before, waiting, starts)

	tail := claim.Token("")
	for token, due := range waiting {
		if tail == "" || due.After(waiting[tail]) {
			tail = token
		}
	}
	lines = len(jcWakeLines(t, r, tail))
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(tail)+"/retry", nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("PERSON-ASK-UNPACED: the operator's retry of %s during the hold answered %d %s; want it served at once", tail, status, body)
	}
	testwait.WithinPolling(t, jcBound, testwait.Poll, "PERSON-ASK-UNPACED: the operator's retry of "+string(tail)+" starting it at "+now.String(), func() bool {
		return r.rt.launchesOf(tail) == 1 && len(jcWakeLines(t, r, tail)) > lines
	})
	wake := jcWakeLines(t, r, tail)
	if line := wake[len(wake)-1]; line["paced"] != false || !jcLastStart(r, tail).at.Equal(now) {
		t.Fatalf("PERSON-ASK-UNPACED: the operator's retry of %s started at %s with the wake line %v; want a start at %s that no pacing held",
			tail, jcLastStart(r, tail).at, line, now)
	}
	delete(waiting, tail)
	after := *before
	after.HeldWakes--
	jcSameQueue(t, r, keys, "PERSON-ASK-UNPACED", "the operator's retry", &after, waiting, starts+1)

	slots := capacityLiveSlots(t, r, keys)
	hold := readCapacityLiveHold(t, r)
	if hold == nil || hold.HeldWakes != len(slots)-starts-1 || hold.HeldAdmissions != len(keys)-len(slots) {
		t.Fatalf("HOLD-STATE: the state's hold %+v; the trace has %d admitted roots, %d of them started and %d roots freed but not admitted",
			hold, len(slots), starts+1, len(keys)-len(slots))
	}
	jcCheckState(t, r, legion, hold)
	return tail
}

func jcSameQueue(t *testing.T, r *pacingLive, keys []string, tag, what string, hold *capacityLiveHold, waiting map[claim.Token]time.Time, starts int) {
	t.Helper()
	if got := len(jcStarts(r, keys)); got != starts {
		t.Fatalf("%s: after %s the ten roots have %d starts; want %d: it released paced work", tag, what, got, starts)
	}
	got := readCapacityLiveHold(t, r)
	if got == nil || !got.Until.Equal(hold.Until) || got.HeldWakes != hold.HeldWakes || got.HeldAdmissions != hold.HeldAdmissions {
		t.Fatalf("%s: after %s the hold reads %+v; want %+v", tag, what, got, hold)
	}
	now := jcWaiting(r)
	for token, due := range waiting {
		if at, held := now[token]; !held || !at.Equal(due) {
			t.Fatalf("%s: after %s the wake of %s is due at %s (waiting %t); want its place at %s", tag, what, token, at, held, due)
		}
	}
	if len(now) != len(waiting) {
		t.Fatalf("%s: after %s %d wakes wait; want %d", tag, what, len(now), len(waiting))
	}
}

func jcControllerStarts(t *testing.T, r *pacingLive, controller claim.Token, launches, lines int, what string) {
	t.Helper()
	now := r.clock.Now()
	testwait.WithinPolling(t, jcBound, testwait.Poll, "CONTROLLER-UNPACED: "+what+" at "+now.String(), func() bool {
		return r.rt.launchesOf(controller) > launches && len(jcWakeLines(t, r, controller)) > lines
	})
	wake := jcWakeLines(t, r, controller)
	line := wake[len(wake)-1]
	if got := r.rt.launchesOf(controller); got != launches+1 || !jcLastStart(r, controller).at.Equal(now) || line["paced"] != false {
		t.Fatalf("CONTROLLER-UNPACED: %s: %d starts of %s, the last at %s with the wake line %v; want one more at %s that no pacing held",
			what, got, controller, jcLastStart(r, controller).at, line, now)
	}
}

func jcCompare(t *testing.T, baseline, refused *jcRun) {
	t.Helper()
	if baseline == nil || refused == nil {
		t.Fatal("BASELINE-COMPARE: a run did not finish, so the two cannot be compared")
	}
	if baseline.starts != [6]int{8, 2} || refused.starts != [6]int{4, 0, 0, 0, 6} {
		t.Fatalf("BASELINE-COMPARE: starts by minute %v without refusals and %v with them; want [8 2 0 0 0 0] and [4 0 0 0 6 0]", baseline.starts, refused.starts)
	}
	if baseline.admissions != [6]int{10} || refused.admissions != [6]int{7, 0, 0, 0, 3} {
		t.Fatalf("BASELINE-COMPARE: admissions by minute %v without refusals and %v with them; want [10 0 0 0 0 0] and [7 0 0 0 3 0]", baseline.admissions, refused.admissions)
	}
	wantSamples := map[time.Duration][2]jcSample{
		time.Minute:     {{starts: 9, waiting: 1, active: 10}, {starts: 4, waiting: 3, active: 7}},
		4 * time.Minute: {{starts: 10, waiting: 0, active: 10}, {starts: 4, waiting: 3, active: 7}},
		5 * time.Minute: {{starts: 10, waiting: 0, active: 10}, {starts: 10, waiting: 0, active: 10}},
	}
	for at, want := range wantSamples {
		if baseline.samples[at] != want[0] || refused.samples[at] != want[1] {
			t.Fatalf("BASELINE-COMPARE: at +%s the runs read %+v and %+v; want %+v and %+v", at, baseline.samples[at], refused.samples[at], want[0], want[1])
		}
	}
	if baseline.turns != refused.turns {
		t.Fatalf("TURNS-GO-ON: the reporters end on turns %v without refusals and %v with them; want the same turns", baseline.turns, refused.turns)
	}
	if baseline.peakActive > jcIssues || refused.peakActive > jcIssues {
		t.Fatalf("ADMISSION-CAP: %d and %d admissions at once; the cap is %d", baseline.peakActive, refused.peakActive, jcIssues)
	}
}

func jcThreshold(t *testing.T, origin time.Time, rate int, from []int, holds bool) (*pacingLive, []*capacityLiveLauncher, [2]int) {
	t.Helper()
	r := jcRig(t, origin, 3, rate)
	keys := []string{r.key(1), r.key(2)}
	for _, key := range keys {
		r.board.show(key, "todo")
	}
	connect := providerCapacityLaunchers(t, r, keys)()
	if rate > 0 {
		awaitCapacityLiveAdmissions(t, r, 2, 1)
		jcAwaitStarts(t, r, keys, 1, "BOOT-WAVE: the first start")
		jcAt(r, jcInterval)
	}
	jcAwaitStarts(t, r, keys, 2, "BOOT-WAVE: both starts")
	workers := []*capacityLiveLauncher{connect(r.token(keys[0], claim.RoleArchitect), 0), connect(r.token(keys[1], claim.RoleArchitect), 1)}
	instants := []time.Duration{31 * time.Second, 45 * time.Second, 90 * time.Second}
	codes := []int{429, 529, 429}
	var turns [2]int
	var cause []capacityLiveRefusal
	for i, reporter := range from {
		worker := workers[reporter]
		turns[reporter]++
		worker.start(turns[reporter])
		jcAt(r, instants[i]-time.Microsecond)
		if i == len(from)-1 {
			jcNoHold(t, r, "HOLD-THRESHOLD", "the last report is still to come")
		}
		jcAt(r, instants[i])
		worker.end(turns[reporter], codes[i])
		cause = append(cause, capacityLiveRefusal{Claim: string(worker.token), Status: codes[i], At: r.origin.Add(instants[i])})
		if i < len(from)-1 || !holds {
			jcNoHold(t, r, "HOLD-THRESHOLD", fmt.Sprintf("the reports %+v", cause))
		}
	}
	if !holds {
		jcAt(r, instants[2])
		jcNoHold(t, r, "HOLD-THRESHOLD", fmt.Sprintf("the reports %+v by +%s", cause, instants[2]))
		if began := capacityLiveLines(t, r, capacityHoldBeganLine); len(began) != 0 {
			t.Fatalf("HOLD-THRESHOLD: the reports %+v logged a hold %v", cause, began)
		}
		return r, workers, turns
	}
	until := r.origin.Add(instants[2] + 2*time.Minute)
	hold := jcHold(t, r, "HOLD-THRESHOLD", "three reports of two claims within sixty seconds across a minute's boundary")
	if !hold.Until.Equal(until) || !sameCapacityLiveCause(hold.Cause, cause) {
		t.Fatalf("HOLD-THRESHOLD: the hold reads %+v; want it from +%s until %s caused by %+v", hold, instants[2], until, cause)
	}
	if began := capacityLiveLines(t, r, capacityHoldBeganLine); len(began) != 1 || !capacityLiveTime(t, began[0]["until"]).Equal(until) {
		t.Fatalf("HOLD-LOG: the log holds the beginnings %v; want one until %s", began, until)
	}
	return r, workers, turns
}

func jcExtensionLog(t *testing.T, origin time.Time) {
	t.Helper()
	r, workers, turns := jcThreshold(t, origin, jcRate, []int{0, 1, 0}, true)
	extensions := []struct {
		reporter int
		at       time.Duration
		status   int
	}{{1, 100 * time.Second, 529}, {0, 110 * time.Second, 429}}
	for _, ext := range extensions {
		worker := workers[ext.reporter]
		turns[ext.reporter]++
		worker.start(turns[ext.reporter])
		jcAt(r, ext.at)
		worker.end(turns[ext.reporter], ext.status)
		jcAwaitHold(t, r, "EXTENSION-HOLDS", fmt.Sprintf("the report at +%s moving the deadline to +%s", ext.at, ext.at+2*time.Minute), func(h *capacityLiveHold) bool {
			return h.Until.Equal(r.origin.Add(ext.at + 2*time.Minute))
		})
	}
	if began := capacityLiveLines(t, r, capacityHoldBeganLine); len(began) != 1 {
		t.Fatalf("HOLD-LOG: a hold that was extended twice logged the beginnings %v; want one", began)
	}
	for _, ext := range extensions {
		until := r.origin.Add(ext.at + 2*time.Minute)
		var moved []map[string]any
		for raw := range strings.SplitSeq(r.logs.String(), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) != nil {
				continue
			}
			msg, _ := line["msg"].(string)
			if !strings.Contains(msg, "capacity") || msg == capacityHoldBeganLine || msg == capacityHoldEndedLine || msg == capacityHoldNoneAtStartLine {
				continue
			}
			if text, _ := line["until"].(string); text != "" && capacityLiveTime(t, text).Equal(until) {
				moved = append(moved, line)
			}
		}
		if len(moved) != 1 {
			t.Errorf("HOLD-LOG-EXTENSION: the report at +%s moved the hold's deadline to %s, and the log holds %d lines for that transition %v; want one log line for each extension of the hold",
				ext.at, until, len(moved), moved)
		}
	}
}

func jcRestart(t *testing.T, origin time.Time, legion string) {
	t.Helper()
	const limit = 6
	r := jcRig(t, origin, limit, jcRate)
	blockers := []string{r.key(97), r.key(98), r.key(99)}
	for _, blocker := range blockers {
		r.board.place(blocker, "in_progress", "", false)
	}
	keys := make([]string, limit+1)
	for i := range keys {
		keys[i] = r.key(i + 1)
		r.board.show(keys[i], "todo")
		if i >= jcReporters {
			r.board.block(keys[i], []string{blockers[max(i-jcReporters-1, 0)]})
		}
	}
	boot := providerCapacityLaunchers(t, r, keys)
	connect := boot()
	awaitCapacityLiveAdmissions(t, r, jcReporters, jcReporters-1)
	for i := range jcReporters {
		jcAt(r, time.Duration(i)*jcInterval)
		jcAwaitStarts(t, r, keys, i+1, fmt.Sprintf("BOOT-WAVE: start %d", i+1))
	}
	launches := jcStarts(r, keys)[:jcReporters]
	var workers [jcReporters]*capacityLiveLauncher
	for i, launch := range launches {
		workers[i] = connect(launch.claim, i)
	}
	a, b := workers[0], workers[1]
	a.start(1)
	b.start(1)
	jcAt(r, 31*time.Second)
	old := []shimwire.LauncherTurnEnded{a.end(1, 429)}
	a.start(2)
	jcAt(r, 45*time.Second)
	old = append(old, b.end(1, 529))
	b.start(2)
	jcAt(r, 90*time.Second)
	old = append(old, a.end(2, 429))
	a.start(3)
	firstUntil := r.origin.Add(90*time.Second + 2*time.Minute)
	jcAwaitHold(t, r, "HOLD-THRESHOLD", "the first hold of the restart trial", func(h *capacityLiveHold) bool { return h.Until.Equal(firstUntil) })

	jcAt(r, 91*time.Second)
	r.d.stop()
	ended := capacityLiveLines(t, r, capacityHoldEndedLine)
	if len(ended) != 1 || ended[0]["cause"] != "daemon stopped" || !capacityLiveTime(t, ended[0]["until"]).Equal(firstUntil) {
		t.Fatalf("HOLD-LOG: the daemon stopped during the hold until %s and logged the ends %v; want one with the cause \"daemon stopped\" and that deadline", firstUntil, ended)
	}
	rebindHeldPorts(t, &r.cfg)
	r.mu.Lock()
	r.sup = nil
	r.mu.Unlock()
	connect = boot()
	if starts := capacityLiveLines(t, r, capacityHoldNoneAtStartLine); len(starts) != 2 {
		t.Fatalf("HOLD-LOG: two daemon starts logged %d lines %q; want one each", len(starts), capacityHoldNoneAtStartLine)
	}
	jcNoHold(t, r, "RESTART-FORGETS", "the daemon started again during the hold")
	if out := capacityLiveStateCommand(t, r, legion, "--json"); strings.Contains(out, `"capacityHold"`) {
		t.Fatalf("RESTART-FORGETS: after the restart legion state --json printed %q; want no hold", out)
	}
	for i, launch := range launches {
		workers[i] = connect(launch.claim, i)
	}
	a, b, c := workers[0], workers[1], workers[2]
	for i, ended := range old {
		worker := a
		if i == 1 {
			worker = b
		}
		worker.sendEnd(ended)
		worker.checkSaved(ended)
		jcNoHold(t, r, "RESTART-FORGETS", "the report "+ended.End.Turn+" of "+string(worker.token)+" from before the restart sent again")
	}
	jcAt(r, 92*time.Second)
	b.start(2)
	b.end(2, 529)
	b.start(3)
	jcNoHold(t, r, "RESTART-FORGETS", "the first new report after the restart")
	jcAt(r, 93*time.Second)
	c.start(1)
	c.end(1, 429)
	c.start(2)
	jcNoHold(t, r, "RESTART-FORGETS", "two new reports of two claims after the restart")
	unblockCapacityLiveIssues(t, r, blockers[0], keys[jcReporters:jcReporters+2])
	jcAwaitState(t, r, "BOOT-WAVE", "two freed roots admitted, one started and one paced", func(s api.State) bool {
		return len(s.Admission.Active) == jcReporters+2 && len(s.WakesWaiting) == 1
	})
	jcAwaitStarts(t, r, keys, jcReporters+1, "BOOT-WAVE: the freed root's start after the restart")
	jcAt(r, 94*time.Second)
	a.start(3)
	a.end(3, 429)
	a.start(4)
	at := r.origin.Add(94 * time.Second)
	until := at.Add(2 * time.Minute)
	hold := jcHold(t, r, "RESTART-FRESH-HOLD", "the third new report after the restart")
	want := []capacityLiveRefusal{
		{Claim: string(b.token), Status: 529, At: r.origin.Add(92 * time.Second)},
		{Claim: string(c.token), Status: 429, At: r.origin.Add(93 * time.Second)},
		{Claim: string(a.token), Status: 429, At: at},
	}
	if !hold.Until.Equal(until) || !sameCapacityLiveCause(hold.Cause, want) || hold.HeldWakes != 1 {
		t.Fatalf("RESTART-FRESH-HOLD: the hold reads %+v; want it until %s caused by the three new reports %+v with one wake held", hold, until, want)
	}
	unblockCapacityLiveIssues(t, r, blockers[1], keys[jcReporters+2:limit])
	hold = jcAwaitHold(t, r, "HOLD-QUIET", "the root freed during the new hold held back from admission", func(h *capacityLiveHold) bool { return h.HeldAdmissions == 1 })
	jcCheckState(t, r, legion, hold)
	jcAt(r, 94*time.Second+jcInterval)
	jcAt(r, 2*time.Minute+94*time.Second-time.Microsecond)
	if starts, slots := len(jcStarts(r, keys)), len(capacityLiveSlots(t, r, keys)); starts != jcReporters+1 || slots != jcReporters+2 {
		t.Fatalf("HOLD-QUIET: just before the new deadline %d starts and %d admissions; want %d and %d", starts, slots, jcReporters+1, jcReporters+2)
	}
	for i, worker := range workers {
		if !worker.working([jcReporters]int{4, 3, 2}[i]) {
			t.Fatalf("TURNS-GO-ON: %s stopped running its turn during the new hold", worker.token)
		}
	}
	jcAt(r, 94*time.Second+2*time.Minute)
	first := jcAwaitStarts(t, r, keys, jcReporters+2, "PACED-RESUME: the held start at the new deadline")[jcReporters+1]
	if testwait.Holds(jcQuiet, testwait.Poll, func() bool { return len(jcStarts(r, keys)) > jcReporters+2 }) {
		t.Fatalf("PACED-RESUME: more than one start at the new deadline: %v", jcStarts(r, keys))
	}
	jcAwaitState(t, r, "PACED-RESUME", "the held root admitted at the new deadline", func(s api.State) bool { return len(s.Admission.Active) == limit })
	next := until.Add(jcInterval)
	jcAt(r, 94*time.Second+2*time.Minute+jcInterval-time.Microsecond)
	if got := len(jcStarts(r, keys)); got != jcReporters+2 {
		t.Fatalf("PACED-RESUME: %d starts before %s; want %d", got, next, jcReporters+2)
	}
	jcAt(r, 94*time.Second+2*time.Minute+jcInterval)
	second := jcAwaitStarts(t, r, keys, jcReporters+3, "PACED-RESUME: the admitted root's start one interval after the new deadline")[jcReporters+2]
	if !first.at.Equal(until) || !second.at.Equal(next) || first.resumed || second.resumed || first.claim == second.claim {
		t.Fatalf("PACED-RESUME: after the new hold the starts %+v and %+v; want distinct first starts at %s and %s", first, second, until, next)
	}
	unblockCapacityLiveIssues(t, r, blockers[2], keys[limit:])
	jcAwaitState(t, r, "ADMISSION-CAP", "the last freed root waiting for a slot under the cap", func(s api.State) bool {
		return len(s.Admission.Active) == limit && slices.Contains(s.Admission.Waiting, keys[limit])
	})
	if testwait.Holds(jcQuiet, testwait.Poll, func() bool { return len(capacityLiveSlots(t, r, keys)) > limit }) {
		t.Fatalf("ADMISSION-CAP: %d admissions after the hold; the cap is %d", len(capacityLiveSlots(t, r, keys)), limit)
	}
	var causes []any
	for _, line := range capacityLiveLines(t, r, capacityHoldEndedLine) {
		causes = append(causes, line["cause"])
	}
	if began := capacityLiveLines(t, r, capacityHoldBeganLine); len(began) != 2 || !slices.Equal(causes, []any{"daemon stopped", "deadline"}) {
		t.Fatalf("HOLD-LOG: the restart trial logged %d beginnings and the ends %v; want two beginnings and the ends [daemon stopped deadline]", len(began), causes)
	}
}

func jcRig(t *testing.T, origin time.Time, admissionCap, rate int) *pacingLive {
	t.Helper()
	r := newPacingLive(t, origin)
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = admissionCap, rate, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	return r
}

func jcAt(r *pacingLive, offset time.Duration) { r.clock.advanceTo(r.origin.Add(offset)) }

func jcStarts(r *pacingLive, keys []string) []waveLaunch {
	architects := make([]claim.Token, len(keys))
	for i, key := range keys {
		architects[i] = r.token(key, claim.RoleArchitect)
	}
	var starts []waveLaunch
	for _, launch := range r.rt.launches() {
		if slices.Contains(architects, launch.claim) {
			starts = append(starts, launch)
		}
	}
	return starts
}

func jcLastStart(r *pacingLive, token claim.Token) waveLaunch {
	var last waveLaunch
	for _, launch := range r.rt.launches() {
		if launch.claim == token {
			last = launch
		}
	}
	return last
}

func jcAwaitStarts(t *testing.T, r *pacingLive, keys []string, n int, what string) []waveLaunch {
	t.Helper()
	var got []waveLaunch
	testwait.WithinPolling(t, jcBound, testwait.Poll, what, func() bool {
		got = jcStarts(r, keys)
		return len(got) >= n
	})
	return got
}

func jcAwaitState(t *testing.T, r *pacingLive, tag, what string, holds func(api.State) bool) {
	t.Helper()
	testwait.WithinPolling(t, jcBound, testwait.Poll, tag+": "+what, r.d.stateMeets(holds))
}

func jcNoHold(t *testing.T, r *pacingLive, tag, after string) {
	t.Helper()
	if testwait.Holds(jcQuiet, testwait.Poll, func() bool { return readCapacityLiveHold(t, r) != nil }) {
		t.Fatalf("%s: after %s a provider capacity hold is in effect: %+v", tag, after, readCapacityLiveHold(t, r))
	}
}

func jcHold(t *testing.T, r *pacingLive, tag, what string) *capacityLiveHold {
	t.Helper()
	return jcAwaitHold(t, r, tag, what, func(*capacityLiveHold) bool { return true })
}

func jcAwaitHold(t *testing.T, r *pacingLive, tag, what string, holds func(*capacityLiveHold) bool) *capacityLiveHold {
	t.Helper()
	var hold *capacityLiveHold
	testwait.WithinPolling(t, jcBound, testwait.Poll, tag+": a provider capacity hold after "+what, func() bool {
		hold = readCapacityLiveHold(t, r)
		return hold != nil && holds(hold)
	})
	return hold
}

func jcCheckHold(t *testing.T, r *pacingLive, tag, what string, until time.Time, wakes, admissions int) *capacityLiveHold {
	t.Helper()
	hold := readCapacityLiveHold(t, r)
	if hold == nil || !hold.Until.Equal(until) || hold.HeldWakes != wakes || hold.HeldAdmissions != admissions {
		t.Fatalf("%s: %s the hold reads %+v; want it until %s with %d wakes and %d admissions held", tag, what, hold, until, wakes, admissions)
	}
	return hold
}

func jcStaysHeld(t *testing.T, r *pacingLive, keys []string, tag string, until time.Time, starts int) {
	t.Helper()
	if testwait.Holds(jcQuiet, testwait.Poll, func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold == nil || !hold.Until.Equal(until) || len(jcStarts(r, keys)) != starts
	}) {
		t.Fatalf("%s: at +%s the hold reads %+v with %d starts; want it still until %s and %d starts",
			tag, r.clock.Now().Sub(r.origin), readCapacityLiveHold(t, r), len(jcStarts(r, keys)), until, starts)
	}
}

func jcWaiting(r *pacingLive) map[claim.Token]time.Time {
	due := map[claim.Token]time.Time{}
	for _, wake := range r.d.state().WakesWaiting {
		due[wake.Claim] = wake.DueAt
	}
	return due
}

func jcWakeLines(t *testing.T, r *pacingLive, token claim.Token) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range capacityLiveLines(t, r, "supervise: wake ran") {
		if line["claim"] == string(token) {
			lines = append(lines, line)
		}
	}
	return lines
}

func jcPacedLines(t *testing.T, r *pacingLive) int {
	t.Helper()
	paced := 0
	for _, line := range capacityLiveLines(t, r, "supervise: wake ran") {
		if line["paced"] == true {
			paced++
		}
	}
	return paced
}

func jcCheckState(t *testing.T, r *pacingLive, legion string, hold *capacityLiveHold) {
	t.Helper()
	out := capacityLiveStateCommand(t, r, legion, "--json")
	var state struct {
		Hold *capacityLiveHold `json:"capacityHold"`
	}
	if err := json.Unmarshal([]byte(out), &state); err != nil {
		t.Fatalf("HOLD-STATE: legion state --json printed %q: %v", out, err)
	}
	if got := state.Hold; got == nil || !got.Until.Equal(hold.Until) || got.HeldWakes != hold.HeldWakes || got.HeldAdmissions != hold.HeldAdmissions ||
		!sameCapacityLiveCause(got.Cause, hold.Cause) {
		t.Fatalf("HOLD-STATE: legion state --json reads the hold %+v; the trace gives %+v", got, hold)
	}
	plain := capacityLiveStateCommand(t, r, legion)
	want := []string{fmt.Sprintf("provider capacity hold until %s: %d wakes and %d admissions held", hold.Until.UTC().Format(time.RFC3339), hold.HeldWakes, hold.HeldAdmissions)}
	for _, refusal := range hold.Cause {
		want = append(want, fmt.Sprintf("  %s received HTTP %d at %s", refusal.Claim, refusal.Status, refusal.At.UTC().Format(time.RFC3339)))
	}
	lines := strings.Split(plain, "\n")
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Fatalf("HOLD-STATE: legion state printed %q without the line %q", plain, line)
		}
	}
}

type jcClaude struct {
	t      *testing.T
	claude *claudecode.Claude
	w      *capacityLiveLauncher
}

func jcAdapter(t *testing.T, w *capacityLiveLauncher) *jcClaude {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(dir, "role.md")
	if err := os.WriteFile(role, []byte("You are the architect."), 0o600); err != nil {
		t.Fatal(err)
	}
	claude, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"/opt/node/bin/node", "/opt/adapter/dist/index.js"}, Claude: "/opt/claude/bin/claude",
		Directory: filepath.Join(dir, "work"), ConfigDir: filepath.Join(dir, "config"), Temporary: filepath.Join(dir, "tmp"),
		Socket: filepath.Join(dir, "tmp", "agent.sock"), RoleText: role, Model: "claude-opus-5-5",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &jcClaude{t: t, claude: claude, w: w}
}

func (c *jcClaude) says(message string) bool {
	return c.claude.Extension("_claude/sdkMessage", json.RawMessage(`{"sessionId":"`+c.w.session+`","message":`+message+`}`)).Result
}

func (c *jcClaude) turn(n, retries int, result string) shimwire.LauncherTurnEnded {
	t, w := c.t, c.w
	t.Helper()
	c.says(`{"type":"system","subtype":"session_state_changed","state":"running"}`)
	for attempt := 1; attempt <= retries; attempt++ {
		if c.says(fmt.Sprintf(jcRetried, attempt)) {
			t.Fatalf("Claude Code's retry %d inside %s read as the turn's result", attempt, w.turn(n))
		}
	}
	if !c.says(result) {
		t.Fatalf("the adapter read no result of %s from %s", w.turn(n), result)
	}
	ending := c.claude.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
	end := shimwire.LauncherTurnEnded{ID: "end-" + w.turn(n), Generation: w.generation, Session: w.session,
		End: shimwire.LauncherTurnEnd{Turn: w.turn(n), Number: uint64(n), Reason: ending.Reason, At: w.r.clock.Now(), Model: ending.Model}}
	if ending.Reason == "failed" {
		end.End.Error = &shimwire.LauncherTurnError{Code: ending.Error.Code, Message: ending.Error.Message, Retryable: ending.Error.Retryable, RetryAt: ending.Error.RetryAt}
	}
	if n > 1 || w.working(n) {
		w.state("")
		testwait.Eventually(t, fmt.Sprintf("%s idle after %s", w.token, w.turn(n)), func() bool {
			m, ok := w.r.supervisor().Machine(w.token)
			return ok && m.Claim().State == supervise.StateIdle
		})
	}
	w.sendEnd(end)
	w.checkSaved(end)
	return end
}
