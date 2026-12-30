package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type orderStep string

const (
	stepNewRun          orderStep = "a new run"
	stepNewResult       orderStep = "a newer result of run 101"
	stepSameTime        orderStep = "another result of run 101 at the same time"
	stepListing         orderStep = "a whole listing"
	stepShortListing    orderStep = "a whole listing without run 101"
	stepOlderListing    orderStep = "a whole listing read before the newest result of run 101"
	stepQueuedListing   orderStep = "a whole listing read while run 101 was queued"
	stepEarlierBuild    orderStep = "an earlier build's write"
	stepClaim           orderStep = "a claim"
	stepPublish         orderStep = "a publication"
	stepRestart         orderStep = "a restart"
	stepExpiry          orderStep = "the record's expiry"
	publishedDuring               = "a publication during "
	reportedApp                   = "57789"
	orderedWindowApp              = "5341305"
	orderedRun          uint64    = 101
	replacingRun        uint64    = 111
	replacingActionsRun uint64    = 201
	longestReportOrder            = 4
)

var orderSteps = []orderStep{stepNewRun, stepNewResult, stepListing, stepShortListing, stepEarlierBuild, stepClaim, stepPublish, stepRestart, stepExpiry,
	stepOlderListing, stepQueuedListing, stepSameTime, publishedDuring + stepNewResult, publishedDuring + stepListing, publishedDuring + stepShortListing, publishedDuring + stepEarlierBuild}

type storedResult struct{ result, at string }

type toldReport struct {
	sum    Summary
	stored map[uint64]storedResult
	doubt  bool
}

type reportOrder struct {
	t       *testing.T
	r       *missedRig
	h       head
	check   string
	steps   []orderStep
	github  []contracts.CIObservation
	before  contracts.CIObservation
	added   int
	results int
	stored  map[uint64]storedResult
	deleted map[uint64]bool
	suited  bool
	adrift  bool
	doubt   bool
	pending func(Publisher)
	told    []toldReport
}

func orderedResult(status, conclusion string) string {
	return strings.TrimSpace(status + " " + conclusion)
}

func resultOf(run contracts.CIObservation) storedResult {
	return storedResult{orderedResult(run.Status, run.Conclusion), run.ObservedAt}
}

type orderStart struct {
	name    string
	check   string
	longest int
	plain   bool
	runs    func(h head) []contracts.CIObservation
}

func orderStarts() (otherApps, actions []orderStart) {
	const ended = "2026-11-19T15:35:00Z"
	first := func(app, suite, ended string) func(h head) contracts.CIObservation {
		return func(h head) contracts.CIObservation {
			run := actionsRun(h, "", orderedRun, suite, "2026-11-19T15:20:00Z", ended)
			run.AppID = app
			return run
		}
	}
	second := func(id uint64, conclusion, started string) func(h head) contracts.CIObservation {
		return func(h head) contracts.CIObservation {
			run := actionsRun(h, "", id, "501", started, "2026-11-19T15:36:00Z")
			run.Conclusion = conclusion
			return run
		}
	}
	runs := func(of ...func(h head) contracts.CIObservation) func(h head) []contracts.CIObservation {
		return func(h head) []contracts.CIObservation {
			all := make([]contracts.CIObservation, len(of))
			for i, run := range of {
				all[i] = run(h)
			}
			return all
		}
	}
	passed := first(contracts.GithubActionsAppID, "500", ended)
	cancelledWhileQueued := func(h head) contracts.CIObservation {
		run := actionsRun(h, "", orderedRun, "500", "2026-11-19T15:10:00Z", "2026-11-19T15:12:00Z")
		run.Conclusion = "cancelled"
		return run
	}
	windowsRun := func(h head) contracts.CIObservation {
		run := actionsRun(h, "", 102, "", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z")
		run.AppID = orderedWindowApp
		return run
	}
	otherApps = []orderStart{
		{"run 101 passed", "test", longestReportOrder - 1, false, runs(first(reportedApp, "", ended), second(102, "cancelled", "2026-11-19T15:30:00Z"))},
		{"run 101 still runs", "test", longestReportOrder - 1, true, runs(first(reportedApp, "", ""), second(102, "cancelled", "2026-11-19T15:30:00Z"))},
		{"a merge-window run 101 of another App below the window's own", checknames.MergeWindowCheck, longestReportOrder - 1, false, runs(first(reportedApp, "", ended), windowsRun)},
	}
	actions = []orderStart{
		{"Actions run 101 below a skipped run", "test", longestReportOrder - 1, true, runs(passed, second(102, "skipped", "2026-11-19T15:30:00Z"))},
		{"Actions run 101 alone, cancelled while it was queued", "test", longestReportOrder - 1, true, runs(cancelledWhileQueued)},
		{"Actions run 101 beside an earlier run that began while it was queued", "test", longestReportOrder - 1, true, runs(passed, second(99, "success", "2026-11-19T15:15:00Z"))},
		{"Actions run 101 beside a later run that began while it was queued", "test", longestReportOrder - 2, true, runs(passed, second(102, "success", "2026-11-19T15:15:00Z"))},
	}
	return otherApps, actions
}

func newReportOrder(t *testing.T, r *missedRig, number int, start orderStart) *reportOrder {
	h := head{recordRunsOwner, recordRunsRepo, strconv.Itoa(number), fmt.Sprintf("%040x", number)}
	o := &reportOrder{t: t, r: r, h: h, check: start.check, stored: map[uint64]storedResult{}}
	for _, run := range start.runs(h) {
		run.CheckName = start.check
		o.delivered(run)
	}
	return o
}

func (start *reportOrder) from(st State, r *missedRig, number int, steps []orderStep) *reportOrder {
	o := *start
	o.r, o.steps, o.stored = r, steps, maps.Clone(start.stored)
	o.h.number, o.h.sha = strconv.Itoa(number), fmt.Sprintf("%040x", number)
	o.github = slices.Clone(start.github)
	for i := range o.github {
		o.github[i].Number, o.github[i].SHA = o.h.number, o.h.sha
	}
	st.Number, st.SHA = o.h.number, o.h.sha
	raw, err := json.Marshal(st)
	o.must(err)
	_, err = r.store.watcher.KV().WatchHandle().Put(testnats.Context(o.t), o.h.key(), raw)
	o.must(err)
	return &o
}

func (o *reportOrder) must(err error) {
	o.t.Helper()
	if err != nil {
		o.t.Errorf("%q: %v", o.steps, err)
		runtime.Goexit()
	}
}

func (o *reportOrder) workflowRun(run contracts.CIObservation) contracts.SuiteEventObservation {
	return contracts.SuiteEventObservation{Owner: o.h.owner, Repo: o.h.repo, Number: o.h.number, SHA: o.h.sha, SuiteID: run.SuiteID,
		Event: "pull_request", Path: ".github/workflows/ci.yaml", Name: "ci", RunID: "7" + run.SuiteID, Attempt: 1, RunStartedAt: run.StartedAt}
}

func (o *reportOrder) delivered(run contracts.CIObservation) {
	o.t.Helper()
	o.stored[run.CheckRunID] = resultOf(run)
	delete(o.deleted, run.CheckRunID)
	if run.CheckRunID == orderedRun {
		o.suited, o.adrift = run.SuiteID != "", false
	}
	if i := slices.IndexFunc(o.github, func(known contracts.CIObservation) bool { return known.CheckRunID == run.CheckRunID }); i >= 0 {
		o.github[i] = run
	} else {
		o.github = append(o.github, run)
	}
	o.must(errorOf(o.r.store.Record(o.t.Context(), run)))
	if run.SuiteID != "" {
		o.must(errorOf(o.r.store.RecordSuiteEvent(o.t.Context(), o.workflowRun(run))))
		o.must(errorOf(o.r.store.RecordSuite(o.t.Context(), completedSuite(o.h, run.SuiteID, 1, run.CompletedAt))))
	}
}

func (o *reportOrder) listed(answer []contracts.CIObservation) {
	o.t.Helper()
	var listing HeadListing
	var workflowRuns []contracts.SuiteEventObservation
	var suites []string
	brought := map[uint64]storedResult{}
	for _, run := range answer {
		listing.Runs = append(listing.Runs, run)
		brought[run.CheckRunID] = resultOf(run)
		if run.SuiteID != "" {
			suites, workflowRuns = append(suites, run.SuiteID), append(workflowRuns, o.workflowRun(run))
			if run.Status == "completed" {
				listing.Suites = append(listing.Suites, completedSuite(o.h, run.SuiteID, 1, run.CompletedAt))
			}
		}
	}
	at := contracts.CIHead{Owner: o.h.owner, Repo: o.h.repo, Number: o.h.number, SHA: o.h.sha}
	writer := &Writer{store: o.r.store}
	_, err := writer.RecordWorkflowRuns(o.t.Context(), at, workflowRuns, suites)
	o.must(err)
	_, err = writer.RecordHeadRuns(o.t.Context(), at, listing)
	o.must(err)
	maps.DeleteFunc(o.stored, func(id uint64, _ storedResult) bool { return o.deleted[id] })
	for id, result := range brought {
		if o.stored[id].at < result.at {
			o.stored[id] = result
		}
	}
	if _, listed := brought[orderedRun]; listed {
		o.suited, o.adrift = o.github[0].SuiteID != "", false
	}
	o.deleted, o.doubt = nil, false
}

func (o *reportOrder) record() (st State, held bool) {
	o.t.Helper()
	entry, err := o.r.store.watcher.KV().WatchHandle().Get(testnats.Context(o.t), o.h.key())
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return State{}, false
	}
	o.must(err)
	o.must(json.Unmarshal(entry.Value(), &st))
	return st, true
}

func runIDsIn(value any, ids map[uint64]bool) {
	switch value := value.(type) {
	case map[string]any:
		if id, held := value["check_run_id"].(float64); held {
			ids[uint64(id)] = true
		}
		for _, member := range value {
			runIDsIn(member, ids)
		}
	case []any:
		for _, member := range value {
			runIDsIn(member, ids)
		}
	}
}

func (o *reportOrder) rewritten() bool {
	o.t.Helper()
	if _, held := o.record(); !held || o.doubt {
		return false
	}
	raw := rewriteHeadAsEarlierBuild(o.t, o.r.store, o.h, func(*State) {})
	var wire any
	o.must(json.Unmarshal(raw, &wire))
	left := map[uint64]bool{}
	runIDsIn(wire, left)
	o.doubt, o.adrift, o.deleted = true, o.suited, map[uint64]bool{}
	for id := range o.stored {
		if !left[id] {
			o.deleted[id] = true
		}
	}
	return true
}

func (o *reportOrder) claim() bool {
	o.t.Helper()
	st, held := o.record()
	if !held || o.pending != nil {
		return false
	}
	now := st.LastEventAt + 2*heldDebounce.Milliseconds()
	claimed, ok, err := o.r.store.ClaimSettlement(o.h.key(), st.Hash(), st.Generation, now, heldDebounce)
	o.must(err)
	if !ok {
		return false
	}
	o.pending = func(pub Publisher) {
		testSummarizer(o.r.store, heldDebounce).publish(pub, o.r.logger, o.h.key(), o.h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, now)
	}
	return true
}

type orderPublisher struct {
	o      *reportOrder
	during func()
}

func (p orderPublisher) Publish(env contracts.Envelope) error {
	var sum Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		return err
	}
	p.o.told = append(p.o.told, toldReport{sum: sum, stored: maps.Clone(p.o.stored), doubt: p.o.doubt})
	if p.during != nil {
		p.during()
	}
	return nil
}

func (o *reportOrder) take(step orderStep) bool {
	o.t.Helper()
	if during, publishes := strings.CutPrefix(string(step), publishedDuring); publishes || step == stepPublish {
		if o.pending == nil && !o.claim() {
			return false
		}
		publish, taken := o.pending, step == stepPublish
		o.pending = nil
		pub := orderPublisher{o: o}
		if publishes {
			pub.during = func() { taken = o.take(orderStep(during)) }
		}
		publish(pub)
		return taken
	}
	switch step {
	case stepNewRun:
		more := []contracts.CIObservation{
			actionsRun(o.h, o.check, replacingRun, "", "2026-11-19T15:46:00Z", "2026-11-19T15:47:00Z"),
			actionsRun(o.h, o.check, replacingActionsRun, "601", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z"),
		}
		more[0].AppID = reportedApp
		if o.added == len(more) {
			return false
		}
		o.added++
		o.delivered(more[o.added-1])
	case stepNewResult:
		run := o.github[0]
		o.before = run
		run.Status, run.Conclusion = "completed", []string{"failure", "success", "cancelled"}[o.results%3]
		o.results++
		run.CompletedAt = time.Date(2026, 11, 19, 16, o.results, 0, 0, time.UTC).Format(time.RFC3339)
		run.ObservedAt = run.CompletedAt
		o.delivered(run)
	case stepSameTime:
		run := o.github[0]
		run.Status, run.CompletedAt = "completed", run.ObservedAt
		run.Conclusion = map[bool]string{true: "success", false: "skipped"}[run.Conclusion == "skipped"]
		o.delivered(run)
	case stepListing:
		o.listed(o.github)
	case stepShortListing:
		o.listed(o.github[1:])
	case stepOlderListing:
		if o.results == 0 {
			return false
		}
		o.listed(append([]contracts.CIObservation{o.before}, o.github[1:]...))
	case stepQueuedListing:
		queued := o.github[0]
		queued.Status, queued.Conclusion, queued.CompletedAt = "queued", "", ""
		queued.StartedAt, queued.ObservedAt = "2026-11-19T15:10:00Z", "2026-11-19T15:10:00Z"
		o.listed(append([]contracts.CIObservation{queued}, o.github[1:]...))
	case stepEarlierBuild:
		return o.rewritten()
	case stepClaim:
		return o.claim()
	case stepRestart:
		lost := o.pending != nil
		o.pending = nil
		return lost
	case stepExpiry:
		if _, held := o.record(); !held {
			return false
		}
		stream, err := o.r.store.kv().Streams().Stream(testnats.Context(o.t), "KV_"+bus.CIStateBucket)
		o.must(err)
		o.must(stream.Purge(testnats.Context(o.t), jetstream.WithPurgeSubject("$KV."+bus.CIStateBucket+"."+o.h.key())))
		o.stored, o.deleted, o.doubt, o.suited, o.adrift = map[uint64]storedResult{}, nil, false, false, false
	}
	return true
}

func (o *reportOrder) replaced() bool {
	by := replacingRun
	if o.github[0].AppID == contracts.GithubActionsAppID {
		by = replacingActionsRun
	}
	return slices.ContainsFunc(o.github, func(run contracts.CIObservation) bool { return run.CheckRunID == by })
}

func hasNoNewestResult(steps []orderStep) bool {
	return slices.Contains(steps, stepSameTime) && slices.ContainsFunc(steps, func(step orderStep) bool {
		return step == stepOlderListing || strings.HasSuffix(string(step), string(stepEarlierBuild))
	})
}

func (start orderStart) covers(steps []orderStep) bool {
	return !hasNoNewestResult(steps) && !slices.ContainsFunc(steps, func(step orderStep) bool {
		overlaps := strings.HasPrefix(string(step), publishedDuring)
		short := overlaps || step == stepOlderListing || step == stepQueuedListing || step == stepSameTime
		return start.plain && overlaps || short && len(steps) == longestReportOrder
	})
}

func saysIncomplete(sum Summary) bool { return sum.RunCounts == nil || sum.RunCounts.Unresolved > 0 }

func (o *reportOrder) wantNothingLost(what string, sum Summary, stored map[uint64]storedResult, doubt bool) {
	o.t.Helper()
	if doubt {
		if !saysIncomplete(sum) {
			o.t.Errorf("%q: %s counts %+v, want it incomplete: an earlier build's write deleted what it does not know, and no whole listing followed", o.steps, what, sum.RunCounts)
		}
		return
	}
	if slices.Contains(sum.SupersededRunIDs, orderedRun) && !o.replaced() {
		o.t.Errorf("%q: %s calls run 101 replaced, want it kept: no run of its App or its workflow file began after it", o.steps, what)
	}
	listed := map[uint64]string{}
	for _, run := range sum.CheckRunDetails {
		listed[run.ID] = orderedResult(run.Status, run.Conclusion)
	}
	for id, held := range stored {
		if listed[id] != held.result && !slices.Contains(sum.SupersededRunIDs, id) {
			o.t.Errorf("%q: %s lists run %d as %q and calls %v replaced, want its newest stored result %q or its replacement named", o.steps, what, id, listed[id], sum.SupersededRunIDs, held.result)
		}
	}
}

func (o *reportOrder) wantTold(told toldReport, now Summary) {
	o.t.Helper()
	results := func(sum Summary) map[uint64]string {
		listed := map[uint64]string{}
		for _, run := range sum.CheckRunDetails {
			listed[run.ID] = orderedResult(run.Status, run.Conclusion)
		}
		return listed
	}
	last := results(told.sum)
	for _, id := range told.sum.SupersededRunIDs {
		last[id] = told.stored[id].result
	}
	for id, held := range results(now) {
		if last[id] != held {
			o.t.Errorf("%q: the settled record reports run %d as %q, and its last settlement said %q", o.steps, id, held, last[id])
		}
	}
}

func (o *reportOrder) run() (ran bool) {
	o.t.Helper()
	told := 0
	for i, step := range o.steps {
		told = len(o.told)
		if !o.take(step) {
			return false
		}
		if i < len(o.steps)-1 {
			continue
		}
		for _, report := range o.told[told:] {
			o.wantNothingLost("the settlement", report.sum, report.stored, report.doubt)
		}
		st, held := o.record()
		if !held {
			continue
		}
		o.wantNothingLost("the record's report", SummaryOf(st), o.stored, o.doubt)
		if loose := looseRuns(st); !o.doubt && len(loose) > 0 {
			o.t.Errorf("%q: the record holds %+v outside its run list, want none that only this build wrote since its last listing", o.steps, loose)
		}
		if st.SettledEmitted {
			o.wantTold(o.told[len(o.told)-1], SummaryOf(st))
		}
	}
	return true
}

func (o *reportOrder) wantNothingStuck(before int) {
	o.t.Helper()
	st, _ := o.record()
	short := strings.HasSuffix(string(o.steps[len(o.steps)-1]), string(stepShortListing))
	first, holdsFirst := o.stored[orderedRun]
	_, replaced := o.stored[replacingRun]
	runs := holdsFirst && !strings.HasPrefix(first.result, "completed") && (!replaced || o.github[0].SuiteID != "")
	if len(o.stored) == 0 || runs || o.adrift {
		if st.SettledEmitted || len(o.told) != before {
			o.t.Errorf("%q: the commit settled as %+v, want it held while run 101 runs, while the suite it belongs to is short of it, or while no run is known", o.steps, o.told[len(o.told)-1].sum.RunCounts)
		}
		return
	}
	if !st.SettledEmitted || st.Claim != nil || len(o.told) == 0 || o.told[len(o.told)-1].sum.Generation != st.Generation {
		o.t.Errorf("%q: with nothing more to come the commit stands settled %t at generation %d after %d settlements, want its last one published", o.steps, st.SettledEmitted, st.Generation, len(o.told))
		return
	}
	last := o.told[len(o.told)-1].sum
	o.wantNothingLost("the last settlement", last, o.stored, false)
	if o.steps[len(o.steps)-1] == stepListing && o.replaced() && !slices.Contains(last.SupersededRunIDs, orderedRun) {
		o.t.Errorf("%q: the last settlement calls %v replaced, want run 101 among them: a later run took its place", o.steps, last.SupersededRunIDs)
	}
	if (!short || !holdsFirst) && saysIncomplete(last) {
		o.t.Errorf("%q: a listing that brought every run the record holds settled as %+v, want it complete", o.steps, last.RunCounts)
	}
}

type orderPublishers map[string]*reportOrder

func (p orderPublishers) Publish(env contracts.Envelope) error {
	var sum Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		return err
	}
	if order := p[sum.Number]; order != nil {
		return orderPublisher{o: order}.Publish(env)
	}
	return nil
}

func postedRunAt(h head, name string, id uint64, conclusion, at string) contracts.CIObservation {
	run := appRunAt(h, name, id, contracts.GithubActionsAppID, conclusion, at)
	run.SuiteID, run.URL = "501", fmt.Sprintf("https://github.com/example-org/example-repo/runs/%d", id)
	return run
}

type renameOrders struct {
	name     string
	run      func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation
	foreign  string
	newer    []contracts.CIObservation
	unlisted bool
	allTimes bool
}

func TestNoOrderOfARenameHidesAFailure(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	reported := func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation {
		return appRunAt(h, name, id, reportedApp, conclusion, at)
	}
	unlinked := func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation {
		run := postedRunAt(h, name, id, conclusion, at)
		if name == "lint" {
			run.URL = ""
		}
		return run
	}
	for _, kind := range []struct {
		name string
		run  func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation
		lone bool
	}{{"a run of another App", reported, false}, {"a run that a workflow posted", postedRunAt, false}, {"a posted run without its link under one new name", unlinked, true}} {
		newer := func(id uint64, name string) contracts.CIObservation {
			return kind.run(h, name, id, "success", "15:50")
		}
		for _, tc := range []renameOrders{
			{name: "alone", foreign: "test", allTimes: true},
			{name: "beside another App's run of its new name", foreign: "lint", unlisted: true},
			{name: "below a newer run of its first name", foreign: "test", newer: []contracts.CIObservation{newer(104, "test")}},
			{name: "below a newer run of its new name", foreign: "test", newer: []contracts.CIObservation{newer(104, "lint")}},
			{name: "below newer runs of two of its names", foreign: "test", newer: []contracts.CIObservation{newer(104, "lint"), newer(105, "test")}},
			{name: "below newer runs of each name", foreign: "lint", newer: []contracts.CIObservation{newer(104, "test"), newer(105, "vet"), newer(106, "lint")}},
			{name: "below a newer run that left its new name", foreign: "test", newer: []contracts.CIObservation{newer(104, "test"), newer(105, "lint"), newer(105, "docs")}},
		} {
			if kind.lone && len(tc.newer) > 0 {
				continue
			}
			tc.run, tc.allTimes = kind.run, tc.allTimes && !kind.lone
			t.Run(kind.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				tc.hideNoFailure(t, h)
			})
		}
	}
}

func (tc renameOrders) hideNoFailure(t *testing.T, h head) {
	const erase, reads = 5, 8
	longest := 4
	failed, other := tc.run(h, "test", 101, "failure", "15:10"), appRunAt(h, tc.foreign, 103, "271000", "success", "15:25")
	newest := map[uint64]contracts.CIObservation{}
	renamed := map[uint64]bool{}
	for _, run := range tc.newer {
		_, held := newest[run.CheckRunID]
		newest[run.CheckRunID], renamed[run.CheckRunID] = run, held
	}
	stands := func(name string, renamedToo bool) bool {
		for id, run := range newest {
			if run.CheckName == name && (renamedToo || !renamed[id]) {
				return true
			}
		}
		return false
	}
	allTimes := [][3]string{{"15:20", "15:20", "15:20"}, {"15:20", "15:30", "15:40"}, {"15:20", "15:30", "15:30"}, {"15:20", "15:20", "15:30"}}
	if !tc.allTimes {
		allTimes, longest = allTimes[:2], 3
	}
	orders := 0
	for _, times := range allTimes {
		for _, results := range [][3]string{{"success", "success", "success"}, {"failure", "success", "success"}, {"success", "failure", "success"}, {"success", "success", "failure"}} {
			names := []string{"test", "lint", "vet"}
			steps := []contracts.CIObservation{failed, other}
			for i, name := range names {
				steps = append(steps, tc.run(h, name, 102, results[i], times[i]))
			}
			var walk func(taken []int)
			walk = func(taken []int) {
				st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
				s, last, covered := &Store{clock: clock.Real()}, 0, true
				for _, step := range taken {
					if step == erase {
						st.Runs, st.RunsWhole = nil, false
						continue
					}
					s.applyCheckRun(&st, steps[step])
					if step > 1 {
						last, covered = max(last, step), covered && stands(names[step-2], false)
					}
				}
				if last > 0 {
					orders++
					listing := []contracts.CIObservation{failed, other}
					for _, run := range tc.newer {
						s.applyCheckRun(&st, run)
					}
					for _, run := range newest {
						listing = append(listing, run)
					}
					if !tc.unlisted {
						listing = append(listing, steps[last])
					}
					s.wholeListing(HeadListing{Runs: listing})(&st)
					sum := SummaryOf(st)
					for range reads {
						if again := SummaryOf(st); !reflect.DeepEqual(again, sum) {
							t.Fatalf("times %v, results %v, steps %v: one read reports %+v and the next %+v", times, results, taken, sum, again)
						}
					}
					runs, incomplete := listedRuns(sum), saysIncomplete(sum)
					replaced := slices.Contains(sum.SupersededRunIDs, 102)
					if last > 2 && !stands("test", true) && runs[101].Conclusion != "failure" || !incomplete && !replaced && runs[102].Conclusion != steps[last].Conclusion {
						t.Fatalf("times %v, results %v, steps %v: the report lists %+v with %v replaced, incomplete %t; want failed run 101, and run 102 as %q or the report incomplete", times, results, taken, sum.CheckRunDetails, sum.SupersededRunIDs, incomplete, steps[last].Conclusion)
					}
					if replaced && !stands(names[last-2], true) || covered && !replaced {
						t.Fatalf("times %v, results %v, steps %v: the report lists %+v with %v replaced; want run 102 replaced once a newer run stands under each of its names, and never without one under its last name %q", times, results, taken, sum.CheckRunDetails, sum.SupersededRunIDs, names[last-2])
					}
					if incomplete && !tc.unlisted && times[0] < times[1] && times[1] < times[2] {
						t.Fatalf("times %v, results %v, steps %v: the report is incomplete, though the times order every name of run 102", times, results, taken)
					}
				}
				if len(taken) == longest {
					return
				}
				for step := range erase + 1 {
					if !slices.Contains(taken, step) {
						walk(append(slices.Clone(taken), step))
					}
				}
			}
			walk(nil)
		}
	}
	t.Logf("%d orders", orders)
}

func TestARenamedRunThatAWorkflowPostedHidesNoFailure(t *testing.T) {
	t.Parallel()
	const suite, ended = "501", "2026-11-19T15:21:00Z"
	for i, tc := range []struct {
		name     string
		newName  string
		renamed  uint64
		unlinked bool
	}{
		{"the failed run is renamed to an earlier name", "lint", 101, false},
		{"the failed run is renamed to a later name", "vet", 101, false},
		{"the passed run is renamed to an earlier name", "lint", 102, false},
		{"the passed run is renamed to a later name", "vet", 102, false},
		{"the failed run is renamed to an earlier name without its link", "lint", 101, true},
		{"the failed run is renamed to a later name without its link", "vet", 101, true},
		{"the passed run is renamed to an earlier name without its link", "lint", 102, true},
		{"the passed run is renamed to a later name without its link", "vet", 102, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4700+i)
			r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
			posted := map[uint64]contracts.CIObservation{
				101: postedReport(h, "test", 101, suite, "failure", "10:00"),
				102: postedReport(h, "test", 102, suite, "success", "20:00"),
			}
			r.record(concludedRun(h, "build", 100, suite, "success", "01:00", "02:00"), posted[101], posted[102])
			renamed := posted[tc.renamed]
			if renamed.CheckName = tc.newName; tc.unlinked {
				renamed.URL = ""
			}
			r.record(renamed, completedSuite(h, suite, 3, ended))
			sum := r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1}, "a posted run that was renamed")
			if listedRuns(sum)[101].Conclusion != "failure" || slices.Contains(sum.SupersededRunIDs, 101) {
				t.Fatalf("the settlement lists %+v with %v replaced, want failed run 101", sum.CheckRunDetails, sum.SupersededRunIDs)
			}
		})
	}
}

func TestARenamedRunThatNewerRunsReplacedUnderEachNameHoldsNothing(t *testing.T) {
	t.Parallel()
	const app = "271000"
	r, h := newMissedRig(t), missedHead(4710)
	queued, running := appRunAt(h, "test", 101, app, "", "15:10"), appRunAt(h, "lint", 101, app, "", "15:11")
	queued.Status, queued.CompletedAt = "queued", ""
	running.Status, running.CompletedAt = "in_progress", ""
	r.record(queued)
	r.record(running)
	r.record(appRunAt(h, "test", 102, app, "success", "15:20"), appRunAt(h, "lint", 103, app, "success", "15:21"), appRunAt(h, "build", 104, app, "failure", "15:22"))
	sum := r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1}, "beside an unfinished run that newer runs replaced under both of its names")
	if !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
		t.Fatalf("runs %v are replaced, want run 101", sum.SupersededRunIDs)
	}
}

func TestEveryOrderOfStepsReportsEachStoredRunAndSettles(t *testing.T) {
	t.Parallel()
	_, actions := orderStarts()
	everyOrderSettles(t, actions)
}

func TestEveryOrderOfStepsReportsEachStoredRunOfAnotherAppAndSettles(t *testing.T) {
	t.Parallel()
	otherApps, _ := orderStarts()
	everyOrderSettles(t, otherApps)
}

func everyOrderSettles(t *testing.T, starts []orderStart) {
	const atOnce = 32
	t.Helper()
	for _, tc := range starts {
		t.Run(tc.name, func(t *testing.T) {
			settling, passing := newMissedRig(t, WithMergeWindowApp(orderedWindowApp)), newMissedRig(t, WithMergeWindowApp(orderedWindowApp))
			start := newReportOrder(t, passing, 1, tc)
			seeded, _ := start.record()
			ended := orderPublishers{}
			orders, number := [][]orderStep{nil}, 1
			total := 0
			for length := 1; length <= tc.longest && !t.Failed(); length++ {
				var taken [][]orderStep
				var mu sync.Mutex
				var running sync.WaitGroup
				free := make(chan struct{}, atOnce)
				for _, prefix := range orders {
					for _, step := range orderSteps {
						steps := append(slices.Clone(prefix), step)
						if !tc.covers(steps) {
							continue
						}
						number++
						number := number
						free <- struct{}{}
						running.Go(func() {
							defer func() { <-free }()
							r, listing := passing, step == stepOlderListing || step == stepQueuedListing || strings.HasSuffix(string(step), string(stepListing)) || strings.HasSuffix(string(step), string(stepShortListing))
							if listing {
								r = settling
							}
							order := start.from(seeded, r, number, steps)
							if !order.run() {
								if listing {
									_ = r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), order.h.key())
								}
								return
							}
							mu.Lock()
							defer mu.Unlock()
							taken = append(taken, steps)
							if listing {
								ended[order.h.number] = order
							}
						})
					}
				}
				running.Wait()
				orders = taken
				total += len(taken)
			}
			t.Logf("%d orders of at most %d steps, %d of them ending with a whole listing", total, tc.longest, len(ended))
			before := map[string]int{}
			for number, order := range ended {
				before[number] = len(order.told)
				if _, held := order.record(); held {
					awaitRowAtStored(t, settling.store, order.h)
				}
			}
			for range 4 {
				settling.fake.Advance(heldBound)
				runSummaryTick(settling.store, ended, heldDebounce, settling.logger)
			}
			for number, order := range ended {
				order.wantNothingStuck(before[number])
			}
		})
	}
}

func TestARecordSettlesFromItsOwnContentWhateverAnotherSpellingHolds(t *testing.T) {
	t.Parallel()
	stillRunning := func(st *State) {
		run := st.Checks["test"]
		run.Status, run.Conclusion = "in_progress", ""
		st.Checks["test"] = run
	}
	for _, tc := range []struct {
		name      string
		unsettled bool
		running   bool
		edit      func(*State)
		after     func(*testing.T, *missedRig, head)
	}{
		{name: "it holds a failure of another run"},
		{name: "it holds a newer failure of the same run", edit: func(st *State) {
			st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 102, AppID: "271000", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:59:00Z"}}
		}},
		{name: "it still runs", running: true, edit: stillRunning},
		{name: "it still runs before this one settles", unsettled: true, running: true, edit: stillRunning},
		{name: "its run list is not whole", edit: func(st *State) { st.RunsWhole = false }},
		{name: "it changes", after: func(t *testing.T, r *missedRig, second head) {
			run := appRun(second, "test", 101, "cancelled")
			run.ObservedAt = "2026-11-19T15:58:00Z"
			r.record(run)
		}},
		{name: "it overflows", after: func(t *testing.T, r *missedRig, second head) { r.put(second, func(st *State) { st.Overflowed = true }) }},
		{name: "it cannot be read", after: func(t *testing.T, r *missedRig, second head) {
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), second.key(), []byte("not a record")); err != nil {
				t.Fatal(err)
			}
			waitCacheStateMissing(t, r.store, second.owner, second.repo, second.number, second.sha)
		}},
		{name: "it is deleted", after: func(t *testing.T, r *missedRig, second head) {
			if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), second.key()); err != nil {
				t.Fatal(err)
			}
			waitCacheStateMissing(t, r.store, second.owner, second.repo, second.number, second.sha)
		}},
		{name: "it expires", after: func(t *testing.T, r *missedRig, second head) {
			r.store.mu.Lock()
			r.store.dropExpiredLocked(second.key())
			r.store.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			first := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			second := head{"Example-Org", "Example-Repo", first.number, first.sha}
			r.record(passedAppRun(first))
			var revision uint64
			settle := func() {
				r.settle(first)
				_, revision = recordRunsStored(t, r.store)
			}
			if !tc.unsettled {
				settle()
			}
			failed := appRun(second, "test", 101, "failure")
			r.record(failed)
			if tc.edit != nil {
				r.put(second, tc.edit)
			}
			reports := func() []Summary {
				t.Helper()
				awaitRowAtStored(t, r.store, first)
				for range 3 {
					r.fake.Advance(heldBound)
					runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
				}
				seconds := 0
				var sums []Summary
				for _, env := range r.pub.all() {
					var sum Summary
					if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
						t.Fatal(err)
					}
					at := first
					if sum.Repo != first.owner+"/"+first.repo {
						at = second
					}
					if env.Topic != contracts.GithubSubject(at.owner, at.repo, "pr."+at.number+".checks") {
						t.Fatalf("the settlement of %s went out on %s", sum.Repo, env.Topic)
					}
					if at == first {
						sums = append(sums, sum)
						continue
					}
					if len(sum.CheckRunDetails) != 1 || sum.CheckRunDetails[0].Conclusion == "success" || sum.RunCounts.Passed != 0 {
						t.Fatalf("the second record settled as %+v, want its own run alone", sum.CheckRunDetails)
					}
					seconds++
				}
				if settled := seconds > 0; settled == tc.running {
					t.Fatalf("the second record published %d settlements on its own topic, want some unless its run still runs", seconds)
				}
				return sums
			}
			check := func(when string) {
				t.Helper()
				sums := reports()
				if _, now := recordRunsStored(t, r.store); now != revision {
					t.Fatalf("%s the first record moved from revision %d to %d", when, revision, now)
				}
				if len(sums) != 1 || len(sums[0].CheckRunDetails) != 1 || sums[0].CheckRunDetails[0].ID != 102 || sums[0].RunCounts.Passed != 1 {
					t.Fatalf("%s the first record's settlements are %+v, want the one of its own passed run", when, sums)
				}
			}
			testwait.Until(t, "the copy to hold the second record", func() (string, bool) {
				_, held := r.store.cached(second.key())
				return second.key(), held
			})
			if tc.unsettled {
				settle()
			}
			check("beside the second record")
			if tc.after != nil {
				tc.after(t, r, second)
				check("once " + tc.name)
			}
		})
	}
}
