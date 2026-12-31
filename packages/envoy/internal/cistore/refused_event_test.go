package cistore

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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

func recordRepeatedRuns(t *testing.T, r *missedRig, h head) {
	t.Helper()
	if _, err := r.store.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", r.store.marked(byWebhook, func(st *State) bool {
		for i := range repeatedRuns {
			run := repeatedRunAt(h, i, "success")
			r.store.applyCheckRun(st, run.ended)
			applySuiteEvent(st, run.end)
			r.store.applySuite(st, run.suite)
		}
		return true
	})); err != nil {
		t.Fatalf("record %d workflow runs at once: %v", repeatedRuns, err)
	}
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
			recordRepeatedRuns(t, r, h)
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
