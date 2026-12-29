package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type toldCheck struct {
	state, reason, whole string
}

type eventReader struct {
	lists  map[string][]string
	states map[string]map[string]toldCheck
}

func wholeState(state, reason, ciCase string, roles, results []string, failedRuns []int64) string {
	return fmt.Sprintf("%s %q %q roles %v results %v failed runs %v", state, reason, ciCase,
		slices.Sorted(slices.Values(roles)), slices.Sorted(slices.Values(results)), failedRuns)
}

func (r *eventReader) ready(head string) bool {
	list, told := r.lists[head]
	return told && !slices.ContainsFunc(list, func(check string) bool { return r.states[head][check].state != model.PassStandsYes })
}

func (r *eventReader) take(event checkStatesEvent) error {
	told := event.Payload
	list, known := r.lists[told.Head]
	news := !known || !sameStringSet(list, told.Checks)
	r.lists[told.Head] = told.Checks
	if r.states[told.Head] == nil {
		r.states[told.Head] = map[string]toldCheck{}
	}
	states := r.states[told.Head]
	maps.DeleteFunc(states, func(check string, _ toldCheck) bool { return !slices.Contains(told.Checks, check) })
	if told.Check != nil {
		state := toldCheck{*told.State, told.Reason, wholeState(*told.State, told.Reason, told.CICase, told.Roles, told.Results, told.FailedCIRunIDs)}
		news = news || states[*told.Check] != state
		states[*told.Check] = state
	}
	if !news {
		return fmt.Errorf("the reader hears again what it knew: %s", event.line())
	}
	return nil
}

func (r *eventReader) takeSettle(events []checkStatesEvent) error {
	type headBefore struct {
		ready bool
		list  []string
	}
	before, loud := map[string]headBefore{}, map[string]bool{}
	for _, event := range events {
		head := event.Payload.Head
		if _, seen := before[head]; !seen {
			before[head] = headBefore{r.ready(head), r.lists[head]}
		}
		loud[head] = loud[head] || !event.Payload.Quiet
		if err := r.take(event); err != nil {
			return err
		}
	}
	for head, was := range before {
		ready := r.ready(head)
		if loud[head] || ready == was.ready {
			continue
		}
		if ready {
			return fmt.Errorf("head %s became ready, and each of its events is quiet", strings.TrimLeft(head, "0"))
		}
		for _, check := range r.lists[head] {
			told, held := r.states[head][check]
			joinedWithNoResult := told.reason == model.PassSubjectReasonNoResult && !slices.Contains(was.list, check)
			if held && told.state != model.PassStandsYes && !joinedWithNoResult {
				return fmt.Errorf("head %s stopped being ready with %s, and each of its events is quiet", strings.TrimLeft(head, "0"), check)
			}
		}
	}
	return nil
}

func (r *eventReader) differs(heads []headStates) []string {
	var differences []string
	for _, head := range heads {
		list, told := r.lists[head.head]
		if told && !sameStringSet(list, head.checks) {
			differences = append(differences, fmt.Sprintf("head %s has the checks %v, and the reader holds %v", strings.TrimLeft(head.head, "0"), head.checks, list))
		}
		for _, state := range head.states {
			want, got := wholeState(state.state, state.reason, state.ciCase, state.roles, state.results, state.failedCIRunIDs), r.states[head.head][state.check].whole
			if !state.deferred && got != want {
				differences = append(differences, fmt.Sprintf("%s at head %s is %s, and the reader holds %s", state.check, strings.TrimLeft(head.head, "0"), want, cmp.Or(got, "nothing")))
			}
		}
	}
	return differences
}

const (
	stopsPart   = 3
	stopsHeads  = 4
	stopsRounds = 45
)

var stopsKinds = []string{"is stopped", "loses its lease", "meets a change"}

var stopsJobs = map[string]string{"c1": checkStatesJob, "c2": "acme-lint"}

type stopsRun struct {
	t        *testing.T
	rig      *checkStatesRig
	random   *rand.Rand
	settler  *checkStatesSettler
	evidence cievents.Reader
	reader   eventReader
	steps    []string
	counts   map[string]int

	listed   []string
	drafts   map[string]int
	open     map[int]bool
	unreadAt int
	runID    int64
	settlers int
	read     int64
}

func (s *stopsRun) step(format string, args ...any) {
	s.steps = append(s.steps, fmt.Sprintf(format, args...))
}

func (s *stopsRun) fail(what string, details ...string) {
	s.t.Helper()
	s.t.Fatalf("%s:\n%s\nafter these steps:\n%s", what, strings.Join(details, "\n"), strings.Join(s.steps, "\n"))
}

func (s *stopsRun) nextSettler(part int) {
	s.settlers++
	s.settler = startedSettler(s.t, s.rig, fmt.Sprintf("settler %d", s.settlers))
	s.settler.schedule.part, s.settler.schedule.rounds = part, 1
	s.evidence = s.settler.evidence
	s.readCI()
}

func (s *stopsRun) readCI() {
	s.settler.evidence = s.evidence
	if s.unreadAt != 0 {
		s.settler.evidence = unreadCI{Reader: s.evidence, head: partsHead(s.unreadAt)}
	}
}

func (s *stopsRun) upload() {
	text := "# Checks\n\n"
	for _, check := range s.listed {
		if job, isCI := stopsJobs[check]; isCI {
			text += checkStatesBlock(check, ciCheckOrdinary+` ci_check="`+job+`"`, "CI runs "+job+".") + "\n"
			continue
		}
		text += checkStatesBlock(check, ciCheckOrdinary, fmt.Sprintf("The server keeps the rule %s names, in draft %d.", check, s.drafts[check])) + "\n"
	}
	s.rig.verification = s.rig.upload(s.t, s.rig.issue, text)
}

func (s *stopsRun) writeHead(head int, open bool) {
	s.open[head] = open
	state := "closed"
	if open {
		state = "open"
	}
	writeHead(s.t, s.rig.database, ciJobRepository, 100+head, partsHead(head), state, s.rig.issue)
}

func (s *stopsRun) result(check string, head int, verdict string, replace bool) {
	if replace {
		s.rig.exec(s.t, `delete from check_results where check_issue_key = $1 and check_block_id = $2 and commit_sha = $3`, s.rig.issue, check, partsHead(head))
	}
	storeResults(s.t, s.rig, check, verdict, partsHead(head))
}

func (s *stopsRun) runCI(check string, head int, conclusion string) {
	s.runID++
	at := ciTime(s.t, ciRunCompletedAt).Add(time.Duration(s.runID) * time.Second).Format(time.RFC3339)
	s.rig.ci.webhook(ciJobRepository, partsHead(head), stopsJobs[check], 9000+s.runID, "completed", conclusion, at)
}

func (s *stopsRun) change() {
	head := 1 + s.random.IntN(stopsHeads)
	ordinary, ci := fmt.Sprintf("n%d", 1+s.random.IntN(4)), fmt.Sprintf("c%d", 1+s.random.IntN(2))
	passes := s.random.IntN(3) > 0
	kind := s.random.IntN(22)
	switch {
	case kind < 8:
		check := ordinary
		if s.random.IntN(3) == 0 {
			check = ci
		}
		if at := slices.Index(s.listed, check); at >= 0 {
			s.listed = slices.Delete(s.listed, at, at+1)
		} else {
			s.listed = append(s.listed, check)
		}
		s.upload()
		s.step("the list becomes %v", s.listed)
	case kind == 8:
		kept := s.listed
		s.listed = nil
		s.upload()
		s.listed = kept
		s.step("the list becomes empty")
		s.counts["empty list"]++
	case kind < 12:
		verdict := map[bool]string{true: "pass", false: "fail"}[passes]
		replace := s.random.IntN(3) > 0
		s.result(ordinary, head, verdict, replace)
		s.step("a %s of %s at head %d (in place of the earlier ones: %v)", verdict, ordinary, head, replace)
	case kind < 15:
		conclusion := map[bool]string{true: "success", false: "failure"}[passes]
		s.runCI(ci, head, conclusion)
		s.step("CI's run %d of %s at head %d is a %s", 9000+s.runID, ci, head, conclusion)
	case kind < 17:
		s.writeHead(head, !s.open[head])
		s.step("head %d is open: %v", head, s.open[head])
	case kind < 19:
		s.drafts[ordinary]++
		s.upload()
		s.step("the words of %s change", ordinary)
	default:
		if s.unreadAt == 0 {
			s.unreadAt = head
		} else {
			s.unreadAt = 0
		}
		s.readCI()
		s.step("CI cannot be read at head %d (0 is none)", s.unreadAt)
	}
	s.rig.owe(s.t, s.rig.issue)
}

func (s *stopsRun) settle(stop string, at int) bool {
	s.t.Helper()
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(s.t.Context()))
	defer cancel()
	parts, disturbed := 0, false
	s.settler.hooks.afterPart = func(string) {
		if parts++; parts != at {
			return
		}
		disturbed = true
		switch stop {
		case "is stopped":
			cancel()
		case "loses its lease":
			lease := checkStatesLeasePrefix + s.rig.issue
			dutytest.LoseLease(s.t, s.rig.database.Pool, lease)
			s.settlers++
			holder := s.rig.newSettler(s.t, fmt.Sprintf("settler %d", s.settlers))
			if !duty.ExclusiveFenced(s.t.Context(), nil, holder.leases, lease, time.Time{}, 0, func(context.Context) {}) {
				s.fail("no other settler could take the lease")
			}
		case "meets a change":
			s.change()
		}
	}
	var closed []int
	for head, open := range s.open {
		if !open {
			closed = append(closed, head)
		}
	}
	ran, failed, owed := s.settler.settle(ctx, s.rig.issue)
	through := ran && !failed && !owed && ctx.Err() == nil
	if !disturbed {
		stop = "runs undisturbed"
	}
	s.step("a settle in parts of %d %s and gets through: %v; it ended %d parts before its last", s.settler.schedule.part, stop, through, parts)
	s.counts[stop]++
	events := checkStateEventsAfter(s.t, s.rig.database, s.read)
	for _, event := range events {
		s.step("  head %s: %s %s/%s, quiet %v, of %v", strings.TrimLeft(event.Payload.Head, "0"), cmp.Or(event.check(), "the list"),
			event.state(), event.Payload.Reason, event.Payload.Quiet, event.Payload.Checks)
	}
	if err := s.reader.takeSettle(events); err != nil {
		s.fail(err.Error())
	}
	for _, head := range closed {
		if !holdsPublishedSet(s.t, s.rig.database, s.rig.issue, ciJobRepository, partsHead(head)) {
			delete(s.reader.lists, partsHead(head))
			delete(s.reader.states, partsHead(head))
		}
	}
	s.read = lastEventID(s.t, s.rig.database)
	if disturbed && stop == "loses its lease" {
		s.nextSettler(stopsPart)
	}
	if through {
		s.compare()
	}
	return through
}

func (s *stopsRun) compare() {
	s.t.Helper()
	computed, err := s.settler.compute(poolguard.WithTransactionTracking(s.t.Context()), s.rig.issue)
	if err != nil {
		s.fail("compute the states: " + err.Error())
	}
	if differences := s.reader.differs(computed.heads); len(differences) > 0 {
		s.fail("after a settle that got through, a reader of the events alone is wrong", differences...)
	}
	s.counts["compared"]++
	if s.unreadAt != 0 && s.open[s.unreadAt] {
		s.counts["compared with CI unread"]++
	}
}

func TestAReaderOfTheEventsAloneIsRightWhereverASettleStops(t *testing.T) {
	t.Parallel()
	var counts [6]map[string]int
	t.Cleanup(func() {
		if slices.ContainsFunc(counts[:], func(counted map[string]int) bool { return counted == nil }) {
			return
		}
		for _, kind := range append(slices.Clone(stopsKinds), "compared with CI unread") {
			settles := 0
			for _, counted := range counts {
				settles += counted[kind]
			}
			if settles < 2*len(counts) {
				t.Errorf("%d settles of %d seeds: %s, want at least two for each seed on average", settles, len(counts), kind)
			}
		}
	})
	for seed := range counts {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			s := &stopsRun{t: t, rig: newCheckStatesRig(t, ""), random: rand.New(rand.NewPCG(uint64(seed), 7332)), counts: map[string]int{},
				reader: eventReader{lists: map[string][]string{}, states: map[string]map[string]toldCheck{}},
				listed: []string{"n1", "c1", "n2", "n3", "c2"}, drafts: map[string]int{}, open: map[int]bool{}}
			s.read = lastEventID(t, s.rig.database)
			s.upload()
			for head := 1; head <= stopsHeads; head++ {
				s.writeHead(head, head < stopsHeads)
				s.result("n1", head, "pass", false)
				s.runCI("c1", head, "success")
			}
			s.nextSettler(1 << 30)
			s.rig.owe(t, s.rig.issue)
			if !s.settle("", 0) {
				s.fail("the first settle, in one transaction as a release before this one, did not get through")
			}
			s.nextSettler(stopsPart)
			told := s.read
			s.rig.owe(t, s.rig.issue)
			if !s.settle("", 0) || s.read != told {
				s.fail("a settle on the rows that one transaction wrote told something again")
			}

			for range stopsRounds {
				for range 1 + s.random.IntN(4) {
					s.change()
				}
				s.settler.schedule.part = 1 + s.random.IntN(stopsPart)
				rarest := slices.MinFunc(stopsKinds, func(a, b string) int { return cmp.Compare(s.counts[a], s.counts[b]) })
				s.settle(rarest, 1+s.random.IntN(stopsPart/s.settler.schedule.part))
			}

			s.unreadAt = 0
			s.readCI()
			s.step("CI can be read at every head")
			s.rig.owe(t, s.rig.issue)
			for try := 0; !s.settle("", 0); try++ {
				if try == 5 {
					s.fail("no settle got through at the end")
				}
			}
			s.rig.owe(t, s.rig.issue)
			told = s.read
			if !s.settle("", 0) || s.read != told {
				s.fail("the last settle told something again")
			}
			t.Logf("%d steps: %v", len(s.steps), s.counts)
			counts[seed] = s.counts
		})
	}
}
