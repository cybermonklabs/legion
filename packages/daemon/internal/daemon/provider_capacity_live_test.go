package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestACapacityHoldStopsLaunchesAndAdmissionsAndEndsWithNoBurst(t *testing.T) {
	for _, tc := range []struct {
		name       string
		refuse     bool
		launches   [6]int
		admissions [6]int
	}{
		{name: "without_refusals", launches: [6]int{8, 2}, admissions: [6]int{10}},
		{name: "with_refusals", refuse: true, launches: [6]int{3, 0, 0, 0, 6, 1}, admissions: [6]int{4, 0, 0, 0, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launches, admissions := runProviderCapacityLive(t, tc.refuse)
			t.Logf("launches by minute %v, persisted admissions by minute %v", launches, admissions)
			if launches != tc.launches || admissions != tc.admissions {
				t.Fatalf("launches by minute %v, persisted admissions by minute %v; want %v and %v", launches, admissions, tc.launches, tc.admissions)
			}
		})
	}
}

func TestProviderCapacityHoldEndsOnRestartAndFreshRefusalsHoldAgain(t *testing.T) {
	const interval = 7500 * time.Millisecond
	r := newPacingLive(t, time.Now().Add(-5*time.Minute).Truncate(time.Minute))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 5, 8, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	keys := []string{r.key(1), r.key(2), r.key(3), r.key(4), r.key(5)}
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	for i, key := range keys {
		r.board.show(key, "todo")
		if i >= 3 {
			r.board.block(key, []string{blocker})
		}
	}
	boot := providerCapacityLaunchers(t, r, keys[:3])
	connect := boot()
	awaitCapacityLiveAdmissions(t, r, 3, 2)
	awaitStarts := func(n int) []waveLaunch {
		t.Helper()
		return testwait.Until(t, fmt.Sprintf("%d runtime starts", n), func() ([]waveLaunch, bool) {
			got := r.rt.launches()
			return got, len(got) == n
		})
	}
	for i := range 3 {
		r.clock.advanceTo(r.origin.Add(time.Duration(i) * interval))
		awaitStarts(i + 1)
	}
	initial := r.rt.launches()
	var workers [3]*capacityLiveLauncher
	var previous [3]shimwire.LauncherTurnEnded
	codes := [...]int{429, 529, 429}
	for i, launch := range initial {
		workers[i] = connect(launch.claim, i)
		workers[i].start(1)
		r.clock.advanceTo(r.origin.Add(time.Duration(58+i) * time.Second))
		previous[i] = workers[i].end(1, codes[i])
		if i < 2 && readCapacityLiveHold(t, r) != nil {
			t.Fatal("a hold opened before the third refusal crossed the minute boundary")
		}
	}
	oldUntil := r.origin.Add(3 * time.Minute)
	if hold := readCapacityLiveHold(t, r); hold == nil || !hold.Until.Equal(oldUntil) {
		t.Fatal("three accepted refusals did not hold the first daemon across the minute boundary")
	}

	r.d.stop()
	ended := capacityLiveLines(t, r, capacityHoldEndedLine)
	if len(ended) != 1 || ended[0]["cause"] != "daemon stopped" || !capacityLiveTime(t, ended[0]["until"]).Equal(oldUntil) {
		t.Fatalf("the daemon stopped during the hold until %s and logged %v, want one end with cause \"daemon stopped\" naming that deadline", oldUntil, ended)
	}
	rebindHeldPorts(t, &r.cfg)
	r.mu.Lock()
	r.sup = nil
	r.mu.Unlock()
	r.clock.advanceTo(r.clock.Now().Add(time.Second))
	connect = boot()
	if starts := capacityLiveLines(t, r, capacityHoldNoneAtStartLine); len(starts) != 2 {
		t.Fatalf("two daemon starts logged %d lines %q, want one for each start", len(starts), capacityHoldNoneAtStartLine)
	}
	noHold := func(after string) {
		t.Helper()
		if hold := readCapacityLiveHold(t, r); hold != nil {
			t.Fatalf("after %s, provider capacity still holds: %+v", after, hold)
		}
	}
	noHold("daemon restart during the old hold")
	for i, launch := range initial {
		worker := connect(launch.claim, i)
		worker.sendEnd(previous[i])
		worker.checkSaved(previous[i])
		workers[i] = worker
		if i == 1 {
			noHold("acknowledging two of the three old receipts")
		}
	}
	noHold("acknowledging all three old receipts")

	reporters := []*capacityLiveLauncher{workers[0], workers[1], workers[0]}
	for i, worker := range reporters {
		n := [...]int{2, 2, 3}[i]
		worker.start(n)
		worker.end(n, codes[i])
		if i < 2 {
			noHold(fmt.Sprintf("%d fresh refusals", i+1))
		}
	}
	workers[0].start(4)
	workers[1].start(3)
	workers[2].start(2)
	until := r.clock.Now().Add(2 * time.Minute)
	hold := readCapacityLiveHold(t, r)
	if hold == nil || !hold.Until.Equal(until) {
		t.Fatalf("fresh refusals did not open a hold until %s: %+v", until, hold)
	}
	checkCapacityLiveWitness(t, hold.Cause, reporters, codes[:], r.clock.Now())
	unblockCapacityLiveIssues(t, r, blocker, keys[3:])
	testwait.Eventually(t, "two new admissions held after restart", func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold != nil && hold.HeldAdmissions == 2
	})
	ticks := len(capacityLiveTickPasses(t, r))
	if result, err := r.apply(t.Context(), "controller", "tick-during-fresh-hold", intake.ControllerTick{}); err != nil || result.Refusal != nil {
		t.Fatalf("controller tick during the fresh hold: result %+v, error %v", result, err)
	}
	testwait.Eventually(t, "the admission pass of the controller tick", func() bool {
		return len(capacityLiveTickPasses(t, r)) > ticks
	})
	if tick := capacityLiveTickPasses(t, r)[ticks]; tick["capacityHeld"] != float64(2) {
		t.Fatalf("the controller tick's pass during the fresh hold = %v; want the two held admissions it did not judge again still counted", tick)
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 2 {
		t.Fatalf("after a controller tick with no fresh reads during the hold, state shows %+v; want the two held admissions still counted", hold)
	}
	r.clock.advanceTo(until.Add(-time.Microsecond))
	if starts, slots := len(r.rt.launches()), len(capacityLiveSlots(t, r, keys)); starts != 3 || slots != 3 {
		t.Fatalf("before fresh hold release: %d starts and %d admissions; want three of each", starts, slots)
	}
	r.clock.advanceTo(until)
	first := awaitStarts(4)[3]
	awaitCapacityLiveAdmissions(t, r, 5, 1)
	noHold("the fresh hold's deadline")
	r.clock.advanceTo(until.Add(interval - time.Microsecond))
	if got := len(r.rt.launches()); got != 4 {
		t.Fatalf("before next paced wake: %d starts; want four", got)
	}
	r.clock.advanceTo(until.Add(interval))
	second := awaitStarts(5)[4]
	if !first.at.Equal(until) || !second.at.Equal(until.Add(interval)) || first.claim == second.claim || first.resumed || second.resumed {
		t.Fatalf("after fresh hold: launches %+v and %+v; want distinct new launches at %s and %s", first, second, until, until.Add(interval))
	}
	for i, worker := range workers {
		worker.requireWorking(4 - i)
	}
	testwait.Eventually(t, "two hold beginnings and the ends [daemon stopped, deadline] in the log", func() bool {
		var causes []any
		for _, line := range capacityLiveLines(t, r, capacityHoldEndedLine) {
			causes = append(causes, line["cause"])
		}
		return len(capacityLiveLines(t, r, capacityHoldBeganLine)) == 2 && slices.Equal(causes, []any{"daemon stopped", "deadline"})
	})
}

func capacityLiveLines(t *testing.T, r *pacingLive, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for raw := range strings.SplitSeq(r.logs.String(), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

func capacityLiveTickPasses(t *testing.T, r *pacingLive) []map[string]any {
	t.Helper()
	var ticks []map[string]any
	for _, line := range capacityLiveLines(t, r, "admission: pass") {
		if line["fact"] == "intake.ControllerTick" {
			ticks = append(ticks, line)
		}
	}
	return ticks
}

func capacityLiveTime(t *testing.T, value any) time.Time {
	t.Helper()
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("log time %v: %v", value, err)
	}
	return at
}

func TestProviderCapacityRefusalsDoNotHoldWithoutTwoClaimsAndPacing(t *testing.T) {
	for _, tc := range []struct {
		name string
		rate int
		from [3]int
	}{
		{name: "one_claim", rate: 8, from: [3]int{0, 0, 0}},
		{name: "pacing_off", from: [3]int{0, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPacingLive(t, time.Now().Add(-time.Minute))
			r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 3, tc.rate, 1
			r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
			r.o.githubAPI = admissionIssuesGitHub(t)
			keys := []string{r.key(1), r.key(2), r.key(3)}
			blocker := r.key(99)
			r.board.place(blocker, "in_progress", "", false)
			for _, key := range keys {
				r.board.show(key, "todo")
			}
			r.board.block(keys[2], []string{blocker})
			connect := providerCapacityLaunchers(t, r, keys[:2])()
			awaitStarts := func(n int) {
				t.Helper()
				testwait.Eventually(t, fmt.Sprintf("%d runtime starts without a hold", n), func() bool {
					return len(r.rt.launches()) == n
				})
			}
			if tc.rate > 0 {
				awaitCapacityLiveAdmissions(t, r, 2, 1)
				awaitStarts(1)
				r.clock.advanceTo(r.origin.Add(7500 * time.Millisecond))
			}
			awaitStarts(2)
			workers := []*capacityLiveLauncher{
				connect(r.token(keys[0], claim.RoleArchitect), 0),
				connect(r.token(keys[1], claim.RoleArchitect), 1),
			}
			var numbers [2]int
			for i, reporter := range tc.from {
				numbers[reporter]++
				worker := workers[reporter]
				worker.start(numbers[reporter])
				worker.end(numbers[reporter], [...]int{429, 529, 429}[i])
			}
			if hold := readCapacityLiveHold(t, r); hold != nil {
				t.Fatalf("invalid set of three refusals opened a hold: %+v", hold)
			}
			unblockCapacityLiveIssues(t, r, blocker, keys[2:])
			if tc.rate > 0 {
				awaitCapacityLiveAdmissions(t, r, 3, 1)
				r.clock.advanceTo(r.origin.Add(15 * time.Second))
			}
			awaitStarts(3)
			awaitCapacityLiveAdmissions(t, r, 3, 0)
		})
	}
}

func runProviderCapacityLive(t *testing.T, refuse bool) (launches, admissions [6]int) {
	t.Helper()
	const (
		issues       = 10
		reporters    = 3
		firstGroup   = 4
		interval     = 7500 * time.Millisecond
		trip         = 2 * interval
		reportPeriod = 30 * time.Second
		lastReport   = trip + 2*time.Minute
		lastRound    = 1 + int((lastReport-trip)/reportPeriod)
		until        = lastReport + 2*time.Minute
		measured     = 6 * time.Minute
	)
	r := newPacingLive(t, time.Now().Add(-measured))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = issues, 8, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	keys := make([]string, issues)
	for i := range keys {
		keys[i] = r.key(i + 1)
		r.board.show(keys[i], "todo")
		if i >= firstGroup {
			r.board.block(keys[i], []string{blocker})
		}
	}
	connect := providerCapacityLaunchers(t, r, keys[:firstGroup])()
	testwait.Eventually(t, "all ten roots recorded, with four slots and three paced wakes", r.d.stateMeets(func(s api.State) bool {
		for _, key := range keys {
			if _, found := s.Issues[key]; !found {
				return false
			}
		}
		return len(s.Admission.Active) == firstGroup && len(s.WakesWaiting) == reporters
	}))

	advance := func(to time.Duration) { r.clock.advanceTo(r.origin.Add(to)) }
	awaitStarts := func(n int) []waveLaunch {
		return testwait.Until(t, fmt.Sprintf("runtime start %d at +%s", n, r.clock.Now().Sub(r.origin)), func() ([]waveLaunch, bool) {
			got := r.rt.launches()
			return got, len(got) >= n
		})
	}
	for i := range reporters {
		advance(time.Duration(i) * interval)
		if got := len(awaitStarts(i + 1)); got != i+1 {
			t.Fatalf("%d launches at startup boundary %d, want %d", got, i+1, i+1)
		}
	}
	var workers [reporters]*capacityLiveLauncher
	for i, launch := range r.rt.launches() {
		workers[i] = connect(launch.claim, i)
		if i < reporters-1 {
			workers[i].start(1)
		}
	}

	var codes [reporters]int
	if refuse {
		codes = [reporters]int{429, 529, 429}
	}
	var replay shimwire.LauncherTurnEnded
	report := func(round int) {
		for i, worker := range workers {
			ended := worker.end(round, codes[i])
			worker.start(round + 1)
			if refuse && round == 1 {
				if i == 0 {
					worker.sendEnd(ended)
					worker.checkSaved(ended)
					replay = ended
				}
				if i < reporters-1 {
					if hold := readCapacityLiveHold(t, r); hold != nil {
						t.Fatalf("hold began after %d distinct refusal ends (including a replay): %+v", i+1, hold)
					}
				}
			}
		}
	}
	report(1)
	held := readCapacityLiveHold(t, r) != nil
	if held {
		hold := checkCapacityLiveHold(t, r, r.origin.Add(trip+2*time.Minute), 0)
		checkCapacityLiveWitness(t, hold.Cause, workers[:], codes[:], r.clock.Now())
		workers[0].requireWorking(2)
	}
	unblockCapacityLiveIssues(t, r, blocker, keys[firstGroup:])
	if held {
		testwait.Eventually(t, "six eligible roots held back by provider capacity", func() bool {
			hold := readCapacityLiveHold(t, r)
			return hold != nil && hold.HeldAdmissions == issues-firstGroup
		})
	} else {
		awaitCapacityLiveAdmissions(t, r, issues, issues-reporters)
	}

	if held {
		if !refuse {
			t.Fatal("successful turn ends triggered a provider-capacity hold")
		}
		for round, at := 2, trip+reportPeriod; at <= lastReport; round, at = round+1, at+reportPeriod {
			advance(at)
			if round == 2 {
				workers[0].sendEnd(replay)
				workers[0].checkSaved(replay)
			}
			checkCapacityLiveHold(t, r, r.origin.Add(at-reportPeriod+2*time.Minute), issues-firstGroup)
			report(round)
			checkCapacityLiveHold(t, r, r.origin.Add(at+2*time.Minute), issues-firstGroup)
		}
		advance(until - time.Microsecond)
		checkCapacityLiveHold(t, r, r.origin.Add(until), issues-firstGroup)
		if starts, slots := len(r.rt.launches()), len(capacityLiveSlots(t, r, keys)); starts != reporters || slots != firstGroup {
			t.Fatalf("just before release: %d starts and %d slots, want %d starts and %d slots", starts, slots, reporters, firstGroup)
		}
		for _, worker := range workers {
			worker.requireWorking(lastRound + 1)
		}
		advance(until)
		awaitStarts(reporters + 1)
		awaitCapacityLiveAdmissions(t, r, issues, issues-reporters-1)
		if hold := readCapacityLiveHold(t, r); hold != nil {
			t.Fatalf("hold still active at its extended deadline: %+v", hold)
		}
		for _, worker := range workers {
			worker.requireWorking(lastRound + 1)
		}
		for i := reporters + 1; i < issues; i++ {
			at := until + time.Duration(i-reporters)*interval
			advance(at - time.Microsecond)
			if got := len(r.rt.launches()); got != i {
				t.Fatalf("before paced start at +%s: %d starts, want %d (no burst)", at, got, i)
			}
			advance(at)
			awaitStarts(i + 1)
		}
	} else {
		nextReport, round := trip+reportPeriod, 2
		for i := reporters; i < issues; i++ {
			at := time.Duration(i) * interval
			advance(at)
			awaitStarts(i + 1)
			if at == nextReport {
				report(round)
				nextReport, round = nextReport+reportPeriod, round+1
			}
		}
		for ; nextReport <= lastReport; nextReport, round = nextReport+reportPeriod, round+1 {
			advance(nextReport)
			report(round)
		}
	}
	advance(measured)
	if hold := readCapacityLiveHold(t, r); hold != nil {
		t.Fatalf("capacity hold at the end of the six-minute window: %+v", hold)
	}
	allStarts := r.rt.launches()
	if len(allStarts) != issues {
		t.Fatalf("runtime captured %d launches, want one for each of %d roots", len(allStarts), issues)
	}
	seen := make(map[claim.Token]bool, issues)
	for i, launch := range allStarts {
		offset := time.Duration(i) * interval
		if held && i >= reporters {
			offset = until + time.Duration(i-reporters)*interval
		}
		if !launch.at.Equal(r.origin.Add(offset)) || launch.resumed || seen[launch.claim] {
			t.Fatalf("launch %d = %+v, want a distinct new launch at +%s", i+1, launch, offset)
		}
		seen[launch.claim] = true
		launches[int(launch.at.Sub(r.origin)/time.Minute)]++
	}
	for _, key := range keys {
		if !seen[r.token(key, claim.RoleArchitect)] {
			t.Fatalf("no architect launch for enrolled issue %s", key)
		}
	}
	slots := capacityLiveSlots(t, r, keys)
	for i, key := range keys {
		at, present := slots[key]
		offset := at.Sub(r.origin)
		if !present || offset < 0 || offset >= measured || (held && (i >= firstGroup && offset < until || i < firstGroup && offset >= trip)) {
			t.Fatalf("admission of %s at +%s (present: %t) falls outside its allowed interval", key, offset, present)
		}
		admissions[int(offset/time.Minute)]++
	}
	logged := r.logs.String()
	const began, extended, ended = `"msg":"provider capacity hold began"`, `"msg":"provider capacity hold extended"`, `"msg":"provider capacity hold ended"`
	if held {
		if strings.Count(logged, began) != 1 || strings.Count(logged, ended) != 1 ||
			strings.Index(logged, began) >= strings.Index(logged, ended) {
			t.Fatal("the hold did not log exactly one beginning followed by one end")
		}
		var moved, want []time.Duration
		for _, line := range capacityLiveLines(t, r, capacityHoldExtendedLine) {
			moved = append(moved, capacityLiveTime(t, line["until"]).Sub(r.origin))
		}
		for at := trip + reportPeriod; at <= lastReport; at += reportPeriod {
			want = append(want, at+2*time.Minute)
		}
		if !slices.Equal(moved, want) || strings.Index(logged, extended) < strings.Index(logged, began) ||
			strings.LastIndex(logged, extended) > strings.Index(logged, ended) {
			t.Fatalf("the rounds of three refusals at one instant logged extensions until %v; want one for each round after the first, until %v, between the beginning and the end", moved, want)
		}
	} else if strings.Contains(logged, began) || strings.Contains(logged, extended) || strings.Contains(logged, ended) {
		t.Fatal("the daemon logged a hold without one taking effect")
	}
	return launches, admissions
}

func unblockCapacityLiveIssues(t *testing.T, r *pacingLive, blocker string, keys []string) {
	t.Helper()
	r.board.place(blocker, "done", "", false)
	for _, key := range keys {
		r.board.block(key, []string{})
		r.board.sequence(key, "U", 2)
		result, err := r.apply(t.Context(), "dispatch", "unblocked:"+key, intake.DispatchIssue{
			Key: key, Seq: 2, Type: "issue.updated", Status: "todo", Title: key, Rank: "U",
			HandedOver: true, ResolvedRepo: liveRepo, Blockers: []string{},
		})
		if err != nil || result.Refusal != nil {
			t.Fatalf("unblock %s: result %+v, error %v", key, result, err)
		}
	}
}

func awaitCapacityLiveAdmissions(t *testing.T, r *pacingLive, slots, waiting int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d admissions and %d waiting wakes", slots, waiting), r.d.stateMeets(func(s api.State) bool {
		return len(s.Admission.Active) == slots && len(s.WakesWaiting) == waiting
	}))
}

func capacityLiveSlots(t *testing.T, r *pacingLive, keys []string) map[string]time.Time {
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), `select issue, admitted_at from slots where issue = any($1::text[])`, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	slots := make(map[string]time.Time, len(keys))
	for rows.Next() {
		var issue string
		var at time.Time
		if err := rows.Scan(&issue, &at); err != nil {
			t.Fatal(err)
		}
		slots[issue] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return slots
}

type capacityLiveHold struct {
	Until          time.Time             `json:"until"`
	HeldWakes      int                   `json:"heldWakes"`
	HeldAdmissions int                   `json:"heldAdmissions"`
	Cause          []capacityLiveRefusal `json:"cause"`
}

type capacityLiveRefusal struct {
	Claim  string    `json:"claim"`
	Status int       `json:"status"`
	At     time.Time `json:"at"`
}

func checkCapacityLiveWitness(t *testing.T, cause []capacityLiveRefusal, workers []*capacityLiveLauncher, codes []int, at time.Time) {
	t.Helper()
	type witness struct {
		claim string
		code  int
	}
	want := make(map[witness]int, len(workers))
	for i, worker := range workers {
		want[witness{string(worker.token), codes[i]}]++
	}
	for _, refusal := range cause {
		got := witness{refusal.Claim, refusal.Status}
		if want[got] == 0 || !refusal.At.Equal(at) {
			t.Fatalf("hold witness %+v: wrong claim, status or receipt time; want %v at %s", cause, want, at)
		}
		want[got]--
		if want[got] == 0 {
			delete(want, got)
		}
	}
	if len(want) != 0 {
		t.Fatalf("hold witness %+v omits %v at %s", cause, want, at)
	}
}

func readCapacityLiveHold(t *testing.T, r *pacingLive) *capacityLiveHold {
	t.Helper()
	var state struct {
		Hold *capacityLiveHold `json:"capacityHold"`
	}
	if err := json.Unmarshal(r.d.stateBody(), &state); err != nil {
		t.Fatalf("decode provider-capacity state: %v", err)
	}
	return state.Hold
}

func checkCapacityLiveHold(t *testing.T, r *pacingLive, until time.Time, waiting int) *capacityLiveHold {
	t.Helper()
	got := readCapacityLiveHold(t, r)
	if got == nil || !got.Until.Equal(until) || got.HeldWakes != 1 || got.HeldAdmissions != waiting {
		t.Fatalf("at +%s hold = %+v; want deadline +%s, one waiting wake and %d waiting admissions",
			r.clock.Now().Sub(r.origin), got, until.Sub(r.origin), waiting)
	}
	return got
}

type capacityLiveRuntime struct {
	agentProgramRuntime
	mu   sync.Mutex
	wave *waveRuntime
	pods map[claim.Token]shimwire.LauncherHello
}

func (r *capacityLiveRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if hello, ok := r.pods[spec.Claim]; ok {
		r.wave.fake().ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(hello.PodUID, spec.Generation),
			Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: hello.Sandbox, PodUID: hello.PodUID,
				Container: runtime.IssuePodContainer, Generation: spec.Generation},
		}})
	}
	return r.wave.Spawn(ctx, spec)
}

func providerCapacityLaunchers(t *testing.T, r *pacingLive, keys []string) func() func(claim.Token, int) *capacityLiveLauncher {
	t.Helper()
	pods := make(map[claim.Token]shimwire.LauncherHello, len(keys))
	kube := newIssueSandboxAPI()
	for _, key := range keys {
		token := r.token(key, claim.RoleArchitect)
		name, uid := sandbox.SandboxName(token), "sandbox-"+key
		object := issueSandbox(name, uid, key, key)
		object["metadata"].(map[string]any)["labels"].(map[string]any)["legion.dev/project"] = r.project
		object["spec"].(map[string]any)["podTemplate"] = map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"legion.dev/project": r.project}},
			"spec": map[string]any{"containers": []any{map[string]any{"name": runtime.IssuePodContainer, "image": "fixture",
				"command": []string{"legion", "launcher", "--role", string(claim.RoleArchitect)}}}},
		}
		kube.putLocked("sandboxes", name, object)
		pod := kube.createPodLocked(name, object)
		credential := "test-launcher-for-" + key
		secret := name + "-architect-boot"
		kube.putLocked("secrets", secret, map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": secret, "namespace": sandboxNamespace,
				"annotations":     map[string]any{"legion.dev/issue": key, launcherPodUID: pod},
				"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": uid}}},
			"data": map[string]any{"LAUNCHER_TOKEN": []byte(credential)},
		})
		pods[token] = shimwire.LauncherHello{Sandbox: name, PodUID: pod, Token: credential, Role: string(claim.RoleArchitect),
			LauncherID: "launcher-" + key, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}, SendsReports: true, DispatchTaskStart: true}
	}
	built := &built{}
	r.o.runtime = fakeRuntime(&capacityLiveRuntime{agentProgramRuntime: agentProgramRuntime{Runtime: r.rt}, wave: r.rt, pods: pods}, built).runtime
	booted := make(chan *taskwayRuns, 1)
	r.o.bootAgentRuns = func(runs *taskwayRuns) { booted <- runs }
	kubeURL := kube.serve(t)
	return func() func(claim.Token, int) *capacityLiveLauncher {
		reconnecting := r.d != nil
		r.boot()
		runs := testwait.Receive(t, "turn-end handler of the booted daemon", booted)
		if runs == nil {
			t.Fatal("booted daemon did not enable the agent-run handler")
		}
		opts := issueSandboxOptions(t, r.st, quietLogger())
		opts.Project, opts.DispatchProject, opts.AgentRuns = r.project, r.cfg.Project, runs
		podsRuntime, err := sandbox.New(t.Context(), sandboxRESTConfig(kubeURL), opts)
		if err != nil {
			t.Fatal(err)
		}
		built.mu.Lock()
		listener := built.conns.(*stream.Listener)
		built.mu.Unlock()
		listener.SetLauncherResolver(podsRuntime.LauncherResolver())
		return func(token claim.Token, i int) *capacityLiveLauncher {
			return dialCapacityLiveLauncher(t, r, listener.Addr(), runs, token, pods[token], i, reconnecting)
		}
	}
}

type capacityLiveLauncher struct {
	t          *testing.T
	r          *pacingLive
	runs       *taskwayRuns
	token      claim.Token
	pod        string
	session    string
	generation uint64
	write      *shimwire.Writer
	read       *shimwire.Reader
}

func dialCapacityLiveLauncher(t *testing.T, r *pacingLive, address string, runs *taskwayRuns, token claim.Token, hello shimwire.LauncherHello, i int, reconnecting bool) *capacityLiveLauncher {
	t.Helper()
	c := testwait.Until(t, "spawn recorded for "+string(token), func() (supervise.Claim, bool) {
		m, ok := r.supervisor().Machine(token)
		if !ok {
			return supervise.Claim{}, false
		}
		c := m.Claim()
		return c, c.Locator != nil
	})
	launch := lastLaunch(t, r.rt.fake(), token)
	if c.Locator.LauncherID() != hello.PodUID || c.Locator.Sandbox == nil || c.Locator.Sandbox.Generation != launch.Generation || c.Generation != launch.Generation {
		t.Fatalf("claim %s does not hold the reporting pod and generation %d: %+v", token, launch.Generation, c.Locator)
	}
	if reconnecting {
		_, registry, _ := runs.held()
		if restored, ok := registry.AgentRun(token); !ok || restored.PodUID != hello.PodUID || restored.Generation != launch.Generation {
			t.Fatalf("daemon did not restore run %d of %s in the original pod: %+v", launch.Generation, token, restored)
		}
	} else if err := runs.Ordered(t.Context(), token, hello.PodUID, launch.Generation, ""); err != nil {
		t.Fatal(err)
	}
	session := fmt.Sprintf("ses_capacity_%d", i+1)
	r.notices.holds(string(token), session)
	network, endpoint, ok := strings.Cut(address, "://")
	if !ok {
		t.Fatalf("invalid worker stream address %q", address)
	}
	bound := testwait.Remaining(t)
	connection, err := net.DialTimeout(network, endpoint, bound)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := connection.SetDeadline(time.Now().Add(bound)); err != nil {
		t.Fatal(err)
	}
	w := &capacityLiveLauncher{t: t, r: r, runs: runs, token: token, pod: hello.PodUID, session: session, generation: launch.Generation,
		write: shimwire.NewWriter(connection), read: shimwire.NewReader(connection)}
	w.send(hello)
	if ack, ok := w.receive().(shimwire.LauncherHelloAck); !ok || !ack.AgentRuns {
		t.Fatal("authenticated launcher hello did not advertise turn-end support")
	}
	return w
}

func (w *capacityLiveLauncher) send(frame shimwire.Frame) {
	w.t.Helper()
	if err := w.write.WriteFrame(frame); err != nil {
		w.t.Fatalf("write %T for %s: %v", frame, w.token, err)
	}
}

func (w *capacityLiveLauncher) receive() shimwire.Frame {
	w.t.Helper()
	line, err := w.read.ReadLine()
	if err != nil {
		w.t.Fatalf("read launcher answer for %s: %v", w.token, err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		w.t.Fatalf("decode launcher answer for %s: %v", w.token, err)
	}
	return frame
}

func (w *capacityLiveLauncher) turn(n int) string { return fmt.Sprintf("turn-%d", n) }

func (w *capacityLiveLauncher) state(turn string) {
	w.t.Helper()
	w.send(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: w.generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: w.session, Conversation: w.session, Turn: turn}}})
}

func (w *capacityLiveLauncher) start(n int) {
	w.t.Helper()
	w.state(w.turn(n))
	testwait.Eventually(w.t, fmt.Sprintf("%s running %s", w.token, w.turn(n)), func() bool { return w.working(n) })
}

func (w *capacityLiveLauncher) working(n int) bool {
	m, ok := w.r.supervisor().Machine(w.token)
	if !ok {
		return false
	}
	c := m.Claim()
	return c.State == supervise.StateWorking && c.Generation == w.generation && c.Session == w.session &&
		c.Locator != nil && c.Locator.LauncherID() == w.pod && w.runs.turnOf(w.token, w.session) == w.turn(n)
}

func (w *capacityLiveLauncher) requireWorking(n int) {
	w.t.Helper()
	if !w.working(n) {
		w.t.Fatalf("%s no longer runs %s of %s in pod %s at generation %d", w.token, w.turn(n), w.session, w.pod, w.generation)
	}
}

func (w *capacityLiveLauncher) end(n, status int) shimwire.LauncherTurnEnded {
	w.t.Helper()
	end := turnEnd(w.generation, w.session, w.turn(n), n)
	end.End.At = w.r.clock.Now()
	if status != 0 {
		end.End.Reason = "failed"
		end.End.Error = &shimwire.LauncherTurnError{Code: strconv.Itoa(status), Message: "provider refused capacity"}
	}
	if n > 1 || w.working(n) {
		w.state("")
		testwait.Eventually(w.t, fmt.Sprintf("%s idle after %s", w.token, w.turn(n)), func() bool {
			m, ok := w.r.supervisor().Machine(w.token)
			return ok && m.Claim().State == supervise.StateIdle
		})
	}
	w.sendEnd(end)
	w.checkSaved(end)
	return end
}

func (w *capacityLiveLauncher) sendEnd(end shimwire.LauncherTurnEnded) {
	w.t.Helper()
	w.send(end)
	answer, ok := w.receive().(shimwire.LauncherTurnEndedAnswer)
	if !ok || answer.ID != end.ID || answer.Error != "" {
		w.t.Fatalf("turn end %s of %s was not acknowledged: %+v", end.End.Turn, w.token, answer)
	}
}

func (w *capacityLiveLauncher) checkSaved(end shimwire.LauncherTurnEnded) {
	w.t.Helper()
	var token claim.Token
	var generation, number uint64
	var code string
	var at time.Time
	err := w.r.st.Pool().QueryRow(w.t.Context(), `select claim_token, generation, number, coalesce(record->'error'->>'code', ''), recorded_at
		from taskway_turn_ends where session = $1 and turn = $2`, end.Session, end.End.Turn).Scan(&token, &generation, &number, &code, &at)
	wantCode := ""
	if end.End.Error != nil {
		wantCode = end.End.Error.Code
	}
	if err != nil || token != w.token || generation != w.generation || number != end.End.Number || code != wantCode || !at.Equal(end.End.At) {
		w.t.Fatalf("stored end of (%s, %s) = %s generation %d number %d code %q at %s, error %v; want %s generation %d number %d code %q at %s",
			end.Session, end.End.Turn, token, generation, number, code, at, err, w.token, w.generation, end.End.Number, wantCode, end.End.At)
	}
}
