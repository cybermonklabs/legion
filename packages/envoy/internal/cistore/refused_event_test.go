package cistore

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const (
	repeatedRuns     = 125
	refusedEventLine = "checks settlement refused"
)

type repeatedRun struct {
	queued, ended contracts.CIObservation
	start, end    contracts.SuiteEventObservation
	suite         contracts.CIObservation
}

func settlementSize(st State) (int, error) {
	env, err := settlementEnvelope(st, contracts.NowMillis())
	if err != nil {
		return 0, err
	}
	return envelopeSize(env)
}

func overflowRecord(t *testing.T, s *Store, key string) {
	t.Helper()
	if _, marked, err := s.casState(key, func(st *State) (bool, error) {
		st.Overflowed = true
		return true, nil
	}); err != nil || !marked {
		t.Fatalf("mark the record of %s overflowed: %t, %v", key, marked, err)
	}
}

func repeatedRunAt(h head, i int, conclusion string) repeatedRun {
	at := func(minute int) string {
		return time.Date(2026, 11, 18, 0, 10*i+minute, 0, 0, time.UTC).Format(time.RFC3339)
	}
	suite, workflowRun := fmt.Sprint(5000+i), 7000+i
	ended := actionsRun(h, strings.Repeat(`"`, 2048), uint64(1000+i), suite, at(1), at(5))
	ended.Conclusion, ended.RunAttempt = conclusion, 1
	ended.URL = fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d", h.owner, h.repo, workflowRun, 1000+i)
	queued := ended
	queued.Status, queued.Conclusion, queued.StartedAt, queued.CompletedAt, queued.ObservedAt = "queued", "", "", "", at(0)
	start := contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite, Event: "pull_request",
		Path: ".github/workflows/ci.yaml", RunID: fmt.Sprint(workflowRun), Attempt: 1, RunStartedAt: at(0)}
	end := start
	end.RunEndedAt = at(6)
	return repeatedRun{queued: queued, ended: ended, start: start, end: end, suite: completedSuite(h, suite, 1, at(6))}
}

func passedRuns(h head) []repeatedRun {
	runs := make([]repeatedRun, repeatedRuns)
	for i := range runs {
		runs[i] = repeatedRunAt(h, i, "success")
	}
	return runs
}

func recordRepeatedAtOnce(t *testing.T, r *missedRig, h head, runs []repeatedRun) {
	t.Helper()
	if _, err := r.store.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", r.store.marked(byWebhook, func(st *State) bool {
		for _, run := range runs {
			r.store.applyCheckRun(st, run.ended)
			applySuiteEvent(st, run.end)
			r.store.applySuite(st, run.suite)
		}
		return true
	})); err != nil {
		t.Fatalf("record %d workflow runs at once: %v", len(runs), err)
	}
}

func listWhole(t *testing.T, r *missedRig, h head, runs []repeatedRun) {
	t.Helper()
	var listing HeadListing
	for _, run := range runs {
		listing.Runs, listing.Suites = append(listing.Runs, run.ended), append(listing.Suites, run.suite)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if changed, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), before.head(), listing); err != nil || !changed {
		t.Fatalf("the full listing changed the record %t, %v; want it to complete the run list", changed, err)
	}
	whole := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if before.holdsEveryRun() || !whole.holdsEveryRun() || whole.Hash() != before.Hash() {
		t.Fatalf("the listing took the run list from whole %t to %t and the hash from %s to %s; want a completed list and the same hash",
			before.holdsEveryRun(), whole.holdsEveryRun(), before.Hash(), whole.Hash())
	}
}

func (r *missedRig) wantReadOfRefused(h head) jetstream.KeyValueEntry {
	r.t.Helper()
	refused := r.wantRefused(h, 1, "without its whole run list")
	if !refused.HoldsEverySuite() || (HeadRecord{state: refused}).LacksAnAttempt("") {
		r.t.Fatal("the record lacks a suite or an attempt, which alone asks for a read")
	}
	r.fake.Advance(heldBound)
	r.wantRefused(h, 1, "ten minutes later")
	request, asked := readRequestOf(r.t, r.store, h)
	if !asked {
		r.t.Fatal("the listener asks for no read of a commit whose event was refused and whose run list is incomplete")
	}
	return request
}

func (r *missedRig) told(what string, observation contracts.SuiteEventObservation) {
	r.t.Helper()
	if _, err := r.store.RecordSuiteEvent(r.t.Context(), observation); err != nil {
		r.t.Fatalf("record %s: %v", what, err)
	}
}

func (r *missedRig) wantRefused(h head, times int, why string) State {
	r.t.Helper()
	before := r.pub.count()
	for range 3 {
		if got := r.settle(h); got != before {
			r.t.Fatalf("%s the head published %d settlements, want none", why, got-before)
		}
	}
	st := getState(r.t, r.store, h.owner, h.repo, h.number, h.sha)
	if refused := strings.Count(r.logs.String(), refusedEventLine); refused != times {
		r.t.Fatalf("%s the listener refused the event %d times, want %d in all: once for each state of the record", why, refused, times)
	}
	if st.Overflowed || st.Claim != nil || SettlementReady(st) {
		r.t.Fatalf("%s the record is overflowed %t, claimed %+v and ready %t; want it open to each later message and not ready", why, st.Overflowed, st.Claim, SettlementReady(st))
	}
	return st
}

func TestALateOrLostStartCostsAHeadOfManyRunsNoEvent(t *testing.T) {
	t.Parallel()
	const (
		first = "the start comes first"
		late  = "the start comes after the queued job"
		lost  = "the start is lost, and its end comes late"
		read  = "the start is lost, and a read of GitHub brings it"
	)
	for _, order := range []string{first, late, lost, read} {
		t.Run(order, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(131)
			recordRepeatedAtOnce(t, r, h, passedRuns(h))
			last := repeatedRunAt(h, repeatedRuns, "failure")
			if order == first {
				r.told("the start", last.start)
			}
			r.record(last.queued)
			if order == late {
				r.told("the start", last.start)
			}
			r.record(last.ended, last.suite)
			if order == first || order == late {
				r.told("the end", last.end)
			} else {
				st := r.wantRefused(h, 1, "with the start lost")
				if run, held := st.listed(checkRunID(last.ended.CheckRunID)); !held || run.Conclusion != "failure" {
					t.Fatalf("the record holds the last run %t as %+v, want its failure", held, run)
				}
				r.fake.Advance(heldBound)
				r.wantRefused(h, 1, "ten minutes later")
				if _, asked := readRequestOf(t, r.store, h); !asked {
					t.Fatal("the listener asks for no read of a head that lacks a workflow's start")
				}
			}
			switch order {
			case lost:
				r.told("the end", last.end)
			case read:
				head := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
				if _, err := (&Writer{store: r.store}).RecordWorkflowRuns(t.Context(), head, []contracts.SuiteEventObservation{last.end}, nil); err != nil {
					t.Fatalf("record the read of the workflow runs: %v", err)
				}
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("with every fact on record the head published %d settlements, want 1", got)
			}
			if sum := r.settled(); *sum.RunCounts != (RunCounts{Failed: 1}) || len(sum.SupersededRunIDs) != repeatedRuns {
				t.Fatalf("the event counts %+v with %d runs replaced, want the last run's failure and %d replaced", *sum.RunCounts, len(sum.SupersededRunIDs), repeatedRuns)
			}
		})
	}
}

func TestAListingThatCompletesTheRunListLetsARefusedEventGoOut(t *testing.T) {
	t.Parallel()
	const otherApp = "271000"
	for i, tc := range []struct {
		name string
		lose func(*State)
	}{
		{"the list is marked incomplete", func(st *State) { st.RunsWhole = false }},
		{"a run stands outside a list that is marked whole", func(st *State) {
			for name, runs := range st.Runs {
				i := slices.IndexFunc(runs, func(run Check) bool { return run.AppID == otherApp })
				st.ChecksByApp = map[string]map[string]AppRun{name: {otherApp: runs[i].appRun()}}
				st.Runs[name] = slices.Delete(runs, i, i+1)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(132+i)
			runs := passedRuns(h)
			recordRepeatedAtOnce(t, r, h, runs)
			other := repeatedRunAt(h, -1, "success")
			other.ended.AppID, other.suite.AppID = otherApp, otherApp
			r.record(other.ended, other.suite)
			r.put(h, tc.lose)
			r.wantReadOfRefused(h)
			listWhole(t, r, h, append(runs, other))
			if got := r.settle(h); got != 1 {
				t.Fatalf("with its run list whole the head published %d settlements, want 1", got)
			}
			if sum := r.settled(); *sum.RunCounts != (RunCounts{Passed: 2}) || len(sum.SupersededRunIDs) != repeatedRuns-1 {
				t.Fatalf("the event counts %+v with %d runs replaced, want one run of each App that passed and %d replaced", *sum.RunCounts, len(sum.SupersededRunIDs), repeatedRuns-1)
			}
		})
	}
}

func TestARefusedEventAsksForNoReadOnceItsRunListIsWhole(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(134)
	runs := passedRuns(h)
	for i := range runs {
		runs[i].end.Path = fmt.Sprintf(".github/workflows/%d.yaml", i)
	}
	recordRepeatedAtOnce(t, r, h, runs)
	r.put(h, func(st *State) { st.RunsWhole = false })
	request := r.wantReadOfRefused(h)
	listWhole(t, r, h, runs)
	if err := (&Writer{store: r.store}).DoneReading(t.Context(), askedRead(contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, request)); err != nil {
		t.Fatal(err)
	}
	r.wantRefused(h, 2, "with its run list whole and each run current")
	if asked := readsAskedUntil(t, r, h, 24*time.Hour); asked != 0 {
		t.Fatalf("the commit asked for %d reads in the 24 hours after its run list was whole, want none", asked)
	}
}

func TestAPassOfTheMergeWindowLetsARefusedEventGoOut(t *testing.T) {
	t.Parallel()
	const app, margin = "5341305", 16
	r, h := newMissedRig(t, WithMergeWindowApp(app)), missedHead(133)
	window := func(id uint64, conclusion, ended string) contracts.CIObservation {
		run := appRun(h, "merge-window", id, conclusion)
		run.AppID, run.CompletedAt, run.ObservedAt = app, ended, ended
		return run
	}
	fill := func(st *State, letters int) {
		r.store.applyCheckRun(st, window(300, "failure", "2026-11-19T15:35:00Z"))
		for i := range letters / 2048 {
			run := repeatedRunAt(h, i, "success")
			r.store.applyCheckRun(st, run.ended)
			r.store.applySuite(st, run.suite)
		}
		r.store.applyCheckRun(st, appRun(h, "filler"+strings.Repeat(`"`, letters%2048), 9000, "success"))
	}
	sizeOf := func(st State) int {
		size, err := settlementSize(st)
		if err != nil {
			t.Fatalf("measure the event: %v", err)
		}
		return size
	}
	letters := sort.Search(maxSettlementBytes, func(letters int) bool {
		st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
		fill(&st, letters)
		return sizeOf(st) > maxSettlementBytes+margin
	})
	if _, err := r.store.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", r.store.marked(byWebhook, func(st *State) bool {
		fill(st, letters)
		return true
	})); err != nil {
		t.Fatalf("record the runs: %v", err)
	}
	refused := r.wantRefused(h, 1, "with a failed merge window")

	r.record(window(301, "success", "2026-11-19T15:50:00Z"))
	passed := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if before, after := sizeOf(refused), sizeOf(passed); before <= maxSettlementBytes || after > maxSettlementBytes || passed.Hash() != refused.Hash() {
		t.Fatalf("the window's pass took the event from %d to %d bytes and the hash from %s to %s; want it from past %d to within it, and the same hash",
			before, after, refused.Hash(), passed.Hash(), maxSettlementBytes)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("after the window's pass the head published %d settlements, want 1", got)
	}
}
