package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnExtendedProviderCapacityHoldLogsEachExtensionOnceAndOutlivesItsFirstDeadline(t *testing.T) {
	const (
		interval = 7500 * time.Millisecond
		trip     = 2 * interval
		extended = trip + 30*time.Second
		quiet    = 400 * time.Millisecond
	)
	legion := buildLegion(t)
	r := newPacingLive(t, time.Now().Add(-5*time.Minute).Truncate(time.Minute))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 5, 8, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	keys := []string{r.key(1), r.key(2), r.key(3), r.key(4)}
	for _, key := range keys {
		r.board.show(key, "todo")
	}
	connect := providerCapacityLaunchers(t, r, keys)()
	awaitCapacityLiveAdmissions(t, r, 4, 3)
	for i := range 3 {
		r.clock.advanceTo(r.origin.Add(time.Duration(i) * interval))
		testwait.Eventually(t, fmt.Sprintf("%d runtime starts", i+1), func() bool { return len(r.rt.launches()) == i+1 })
	}
	var workers [3]*capacityLiveLauncher
	for i, launch := range r.rt.launches() {
		workers[i] = connect(launch.claim, i)
		workers[i].start(1)
	}
	for i, code := range [...]int{429, 529, 429} {
		workers[i].end(1, code)
		workers[i].start(2)
	}
	firstUntil, until := r.origin.Add(trip+2*time.Minute), r.origin.Add(extended+2*time.Minute)
	if hold := readCapacityLiveHold(t, r); hold == nil || !hold.Until.Equal(firstUntil) || hold.HeldWakes != 1 {
		t.Fatalf("three refusals from three claims at +%s gave the hold %+v; want one until +%s that holds the fourth wake", trip, hold, firstUntil.Sub(r.origin))
	}
	testwait.Eventually(t, "the hold's beginning in the log", func() bool { return len(capacityLiveLines(t, r, capacityHoldBeganLine)) > 0 })
	if began, moved := capacityLiveLines(t, r, capacityHoldBeganLine), capacityLiveLines(t, r, capacityHoldExtendedLine); len(began) != 1 ||
		!capacityLiveTime(t, began[0]["until"]).Equal(firstUntil) || len(moved) != 0 {
		t.Fatalf("the hold's start logged the beginnings %v and the extensions %v; want one beginning until %s and no extension", began, moved, firstUntil)
	}

	r.clock.advanceTo(r.origin.Add(extended))
	workers[0].end(2, 529)
	workers[0].start(3)
	workers[1].end(2, 429)
	workers[1].start(3)
	hold := readCapacityLiveHold(t, r)
	if hold == nil || !hold.Until.Equal(until) || hold.HeldWakes != 1 {
		t.Fatalf("a fourth refusal at +%s within a minute of the first three gave the hold %+v; want it extended to +%s", extended, hold, until.Sub(r.origin))
	}
	checkCapacityLiveExtension(t, hold.Cause, capacityLiveRefusal{Claim: string(workers[0].token), Status: 529, At: r.origin.Add(extended)})
	testwait.Eventually(t, "the hold's extension in the log", func() bool { return len(capacityLiveLines(t, r, capacityHoldExtendedLine)) > 0 })
	moved := capacityLiveLines(t, r, capacityHoldExtendedLine)
	if len(moved) != 1 || !capacityLiveTime(t, moved[0]["until"]).Equal(until) || moved[0]["project"] != r.cfg.Project {
		t.Fatalf("one refusal that moved the deadline and one at the same instant that did not logged the extensions %v; want one for project %s until %s", moved, r.cfg.Project, until)
	}
	if logged := capacityLiveLoggedCause(t, moved[0]); !sameCapacityLiveCause(logged, hold.Cause) {
		t.Fatalf("the extension line names the refusals %+v; want the cause of the extended hold %+v", logged, hold.Cause)
	}
	checkCapacityLiveStateCommand(t, r, legion, until, 1, 0, hold.Cause)

	r.clock.advanceTo(firstUntil)
	if testwait.Holds(quiet, testwait.Poll, func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold == nil || !hold.Until.Equal(until) || len(r.rt.launches()) != 3
	}) {
		t.Fatalf("at the first deadline +%s the hold is %+v with %d starts; want the hold until +%s and the fourth wake still held",
			firstUntil.Sub(r.origin), readCapacityLiveHold(t, r), len(r.rt.launches()), until.Sub(r.origin))
	}
	checkCapacityLiveStateCommand(t, r, legion, until, 1, 0, hold.Cause)
	if ended := capacityLiveLines(t, r, capacityHoldEndedLine); len(ended) != 0 {
		t.Fatalf("the log holds the ends %v at the first deadline of an extended hold", ended)
	}

	r.clock.advanceTo(until.Add(-time.Microsecond))
	if got := len(r.rt.launches()); got != 3 || readCapacityLiveHold(t, r) == nil {
		t.Fatalf("just before the extended deadline: %d starts and the hold %+v; want three starts and the hold", got, readCapacityLiveHold(t, r))
	}
	r.clock.advanceTo(until)
	fourth := testwait.Until(t, "the held wake at the extended deadline", func() (waveLaunch, bool) {
		launches := r.rt.launches()
		if len(launches) < 4 {
			return waveLaunch{}, false
		}
		return launches[3], true
	})
	if !fourth.at.Equal(until) || fourth.resumed {
		t.Fatalf("the held wake launched %+v; want a new launch at the extended deadline %s", fourth, until)
	}
	if hold := readCapacityLiveHold(t, r); hold != nil {
		t.Fatalf("the hold %+v stayed after its extended deadline", hold)
	}
	testwait.Eventually(t, "one beginning, one extension and one end at the deadline, in that order", func() bool {
		ended := capacityLiveLines(t, r, capacityHoldEndedLine)
		return len(ended) == 1 && ended[0]["cause"] == "deadline"
	})
	var order []string
	for raw := range strings.SplitSeq(r.logs.String(), "\n") {
		var line struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(raw), &line) == nil && strings.HasPrefix(line.Msg, "provider capacity hold ") {
			order = append(order, line.Msg)
		}
	}
	if want := []string{capacityHoldBeganLine, capacityHoldExtendedLine, capacityHoldEndedLine}; !slices.Equal(order, want) {
		t.Fatalf("the log gives the hold lines %q; want %q", order, want)
	}
	workers[0].requireWorking(3)
	workers[1].requireWorking(3)
	workers[2].requireWorking(2)
}

func checkCapacityLiveExtension(t *testing.T, cause []capacityLiveRefusal, moved capacityLiveRefusal) {
	t.Helper()
	claims := map[string]bool{}
	for _, refusal := range cause {
		claims[refusal.Claim] = true
	}
	names := slices.ContainsFunc(cause, func(refusal capacityLiveRefusal) bool {
		return refusal.Claim == moved.Claim && refusal.Status == moved.Status && refusal.At.Equal(moved.At)
	})
	if len(cause) != 3 || !names || len(claims) < 2 ||
		cause[len(cause)-1].At.Sub(cause[0].At) > time.Minute {
		t.Fatalf("the extended hold gives the cause %+v; want three refusals from two or more claims within one minute, with %+v",
			cause, moved)
	}
}

func capacityLiveLoggedCause(t *testing.T, line map[string]any) []capacityLiveRefusal {
	t.Helper()
	raw, err := json.Marshal(line["refusals"])
	if err != nil {
		t.Fatal(err)
	}
	var cause []capacityLiveRefusal
	if err := json.Unmarshal(raw, &cause); err != nil {
		t.Fatalf("the log line %v names the refusals %s: %v", line, raw, err)
	}
	return cause
}
