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

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

type heldClaim struct {
	claimed State
	now     int64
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
	pending *heldClaim
	told    []toldReport
	last    []byte
	expired bool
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
	o.record()
	return o
}

func (start *reportOrder) from(r *missedRig, number int, step orderStep) *reportOrder {
	o := *start
	o.r, o.steps, o.stored, o.deleted, o.told = r, append(slices.Clone(start.steps), step), maps.Clone(start.stored), maps.Clone(start.deleted), slices.Clip(start.told)
	o.h.number, o.h.sha = strconv.Itoa(number), fmt.Sprintf("%040x", number)
	o.github = slices.Clone(start.github)
	for i := range o.github {
		o.github[i].Number, o.github[i].SHA = o.h.number, o.h.sha
	}
	o.before.Number, o.before.SHA = o.h.number, o.h.sha
	var record map[string]json.RawMessage
	o.must(json.Unmarshal(start.last, &record))
	record["number"], record["sha"] = json.RawMessage(strconv.Quote(o.h.number)), json.RawMessage(strconv.Quote(o.h.sha))
	raw, err := json.Marshal(record)
	o.must(err)
	_, err = r.store.watcher.KV().WatchHandle().Put(testnats.Context(o.t), o.h.key(), raw)
	o.must(err)
	if start.expired {
		o.expire()
	}
	return &o
}

func (o *reportOrder) expire() {
	o.t.Helper()
	stream, err := o.r.store.kv().Streams().Stream(testnats.Context(o.t), "KV_"+bus.CIStateBucket)
	o.must(err)
	o.must(stream.Purge(testnats.Context(o.t), jetstream.WithPurgeSubject("$KV."+bus.CIStateBucket+"."+o.h.key())))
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
	if o.expired = errors.Is(err, jetstream.ErrKeyNotFound); o.expired {
		return State{}, false
	}
	o.must(err)
	o.last = entry.Value()
	o.must(json.Unmarshal(o.last, &st))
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
	o.pending = &heldClaim{claimed, now}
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
		claimed, now, taken := o.pending.claimed, o.pending.now, step == stepPublish
		o.pending = nil
		pub := orderPublisher{o: o}
		if publishes {
			pub.during = func() { taken = o.take(orderStep(during)) }
		}
		testSummarizer(o.r.store, heldDebounce).publish(pub, o.r.logger, o.h.key(), o.h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, now)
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
		o.expire()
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
	told := len(o.told)
	if !o.take(o.steps[len(o.steps)-1]) {
		return false
	}
	for _, report := range o.told[told:] {
		o.wantNothingLost("the settlement", report.sum, report.stored, report.doubt)
	}
	st, held := o.record()
	if !held {
		return true
	}
	o.wantNothingLost("the record's report", SummaryOf(st), o.stored, o.doubt)
	if loose := looseRuns(st); !o.doubt && len(loose) > 0 {
		o.t.Errorf("%q: the record holds %+v outside its run list, want none that only this build wrote since its last listing", o.steps, loose)
	}
	if st.SettledEmitted {
		o.wantTold(o.told[len(o.told)-1], SummaryOf(st))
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
	type report func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation
	for _, kind := range []struct {
		name       string
		run, newer report
		allTimes   bool
	}{{"a run of another App", reported, reported, true}, {"a run that a workflow posted", postedRunAt, postedRunAt, true}, {"a posted run without its link under one new name", unlinked, postedRunAt, false}} {
		newer := func(id uint64, name string) contracts.CIObservation {
			return kind.newer(h, name, id, "success", "15:50")
		}
		for _, tc := range []renameOrders{
			{name: "alone", foreign: "test", allTimes: true},
			{name: "beside another App's run named lint", foreign: "lint", unlisted: true},
			{name: "below a newer run named test", foreign: "test", newer: []contracts.CIObservation{newer(104, "test")}},
			{name: "below a newer run named lint", foreign: "test", newer: []contracts.CIObservation{newer(104, "lint")}},
			{name: "below newer runs named lint and test", foreign: "test", newer: []contracts.CIObservation{newer(104, "lint"), newer(105, "test")}},
			{name: "below newer runs of each name", foreign: "lint", newer: []contracts.CIObservation{newer(104, "test"), newer(105, "vet"), newer(106, "lint")}},
			{name: "below a newer run that left the name lint", foreign: "test", newer: []contracts.CIObservation{newer(104, "test"), newer(105, "lint"), newer(105, "docs")}},
		} {
			tc.run, tc.allTimes = kind.run, tc.allTimes && kind.allTimes
			t.Run(kind.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				tc.hideNoFailure(t, h)
			})
		}
	}
}

func (tc renameOrders) hideNoFailure(t *testing.T, h head) {
	const erase, reads = 5, 2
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
	for run := range 2 * len(allTimes) {
		names, times := [][]string{{"test", "lint", "vet"}, {"lint", "vet", "test"}}[run/len(allTimes)], allTimes[run%len(allTimes)]
		for _, results := range [][3]string{{"success", "success", "success"}, {"failure", "success", "success"}, {"success", "failure", "success"}, {"success", "success", "failure"}} {
			steps := []contracts.CIObservation{failed, other}
			for i, name := range names {
				steps = append(steps, tc.run(h, name, 102, results[i], times[i]))
			}
			var walk func(taken []int)
			walk = func(taken []int) {
				st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
				s, last, covered, linked := &Store{clock: clock.Real()}, 0, true, false
				for _, step := range taken {
					if step == erase {
						st.Runs, st.RunsWhole = nil, false
						continue
					}
					s.applyCheckRun(&st, steps[step])
					if step > 1 {
						last, covered, linked = max(last, step), covered && stands(names[step-2], false), linked || steps[step].URL != ""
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
							t.Fatalf("names %v, times %v, results %v, steps %v: one read reports %+v and the next %+v", names, times, results, taken, sum, again)
						}
					}
					runs, incomplete := listedRuns(sum), saysIncomplete(sum)
					replaced := slices.Contains(sum.SupersededRunIDs, 102)
					dated := !slices.ContainsFunc(taken, func(step int) bool {
						return step > 1 && step < erase && step != last && times[step-2] == times[last-2]
					})
					shown, erased := linked && dated, slices.Contains(taken, erase)
					replaces := names[last-2] == "test" && linked && (dated || erased)
					if !replaces && !stands("test", true) && runs[101].Conclusion != "failure" || !incomplete && !replaced && runs[102].Conclusion != steps[last].Conclusion {
						t.Fatalf("names %v, times %v, results %v, steps %v: the report lists %+v with %v replaced, incomplete %t; want failed run 101, and run 102 as %q or the report incomplete", names, times, results, taken, sum.CheckRunDetails, sum.SupersededRunIDs, incomplete, steps[last].Conclusion)
					}
					if shown && names[last-2] == "test" && !slices.Contains(sum.SupersededRunIDs, 101) {
						t.Fatalf("names %v, times %v, results %v, steps %v: the report calls %v replaced, want run 101 among them: the times show that run 102 is test", names, times, results, taken, sum.SupersededRunIDs)
					}
					under := stands(names[last-2], false)
					want := linked && covered || shown && under
					if want && !replaced || replaced && !want && !(erased && linked && under) {
						t.Fatalf("names %v, times %v, results %v, steps %v: the report lists %+v with %v replaced; want run 102 replaced once a copy has its link and a newer run stands under its last name, %q, or under each name where the times do not show the last", names, times, results, taken, sum.CheckRunDetails, sum.SupersededRunIDs, names[last-2])
					}
					if incomplete && linked && !tc.unlisted && times[0] < times[1] && times[1] < times[2] || !incomplete && !linked {
						t.Fatalf("names %v, times %v, results %v, steps %v: the report is incomplete %t; want it complete where the times order every name of run 102 and a copy has its link, and incomplete where no copy has it", names, times, results, taken, incomplete)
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

func TestARenamedRunCountsUnderItsLastNameWhereTheTimesShowIt(t *testing.T) {
	t.Parallel()
	const suite, app = "501", "271000"
	number := 4720
	for _, posted := range []bool{false, true} {
		for _, times := range []struct {
			name, before, after string
			shown, unended      bool
		}{
			{"its last name has the later end", "15:20", "15:30", true, false},
			{"its last name has only a start, after the end under the first", "15:20", "15:30", true, true},
			{"both names have one end", "15:30", "15:30", false, false},
			{"its first name has no end", "", "15:30", false, false},
		} {
			for _, tc := range []struct {
				name          string
				others        map[uint64]string
				result        string
				shown, hidden RunCounts
				replaced      uint64
			}{
				{"above an older run that has not ended", map[uint64]string{101: ""}, "success", RunCounts{Passed: 1}, RunCounts{}, 101},
				{"above an older failed run", map[uint64]string{101: "failure"}, "success", RunCounts{Passed: 1}, RunCounts{Passed: 1, Failed: 1}, 101},
				{"below a newer run of its last name", map[uint64]string{103: "success"}, "failure", RunCounts{Passed: 1}, RunCounts{Passed: 1, Failed: 1}, 102},
			} {
				number++
				h := missedHead(number)
				t.Run(fmt.Sprintf("posted by a workflow %t, %s, %s", posted, times.name, tc.name), func(t *testing.T) {
					r := newMissedRig(t)
					reported := func(name string, id uint64, conclusion, at string) contracts.CIObservation {
						run := appRunAt(h, name, id, app, conclusion, at)
						if posted {
							run = postedRunAt(h, name, id, conclusion, at)
						}
						return run
					}
					started := func(run contracts.CIObservation, at string) contracts.CIObservation {
						run.StartedAt, run.ObservedAt, run.CompletedAt = at, at, ""
						return run
					}
					first, last := reported("lint", 102, tc.result, times.before), reported("test", 102, tc.result, times.after)
					if times.before == "" {
						first = started(first, "2026-11-19T15:12:00Z")
					}
					if times.unended {
						last = started(last, last.CompletedAt)
					}
					if posted {
						r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
					}
					for id, conclusion := range tc.others {
						other := reported("test", id, conclusion, map[bool]string{true: "15:10", false: "15:50"}[id < 102])
						if conclusion == "" {
							other = started(other, other.CompletedAt)
							other.Status = "in_progress"
						}
						r.record(other)
					}
					r.record(first, last)
					if posted {
						r.record(completedSuite(h, suite, 2, "2026-11-19T15:55:00Z"))
					}
					want, replaced := tc.hidden, []uint64(nil)
					if times.shown {
						want, replaced = tc.shown, []uint64{tc.replaced}
					}
					if want == (RunCounts{}) {
						if told := r.settle(h); told != 0 {
							t.Fatalf("the commit settled %d times as %+v, want it held: run 101 can still be a run of test", told, r.settled().RunCounts)
						}
						return
					}
					if sum := r.wantSettled(h, 1, want, "beside a renamed run"); !slices.Equal(sum.SupersededRunIDs, replaced) || saysIncomplete(sum) {
						t.Fatalf("runs %v are replaced and the report is incomplete %t, want %v replaced and it complete", sum.SupersededRunIDs, saysIncomplete(sum), replaced)
					}
				})
			}
		}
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
			ended := orderPublishers{}
			orders, number := []*reportOrder{start}, 1
			total := 0
			for length := 1; length <= tc.longest && !t.Failed(); length++ {
				var taken []*reportOrder
				var mu sync.Mutex
				var running sync.WaitGroup
				free := make(chan struct{}, atOnce)
				for _, prefix := range orders {
					for _, step := range orderSteps {
						if !tc.covers(append(slices.Clone(prefix.steps), step)) {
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
							order := prefix.from(r, number, step)
							if !order.run() {
								if listing {
									_ = r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), order.h.key())
								}
								return
							}
							mu.Lock()
							defer mu.Unlock()
							taken = append(taken, order)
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

func TestEveryReaderOfARunKnowsWhatAnyOfItsCopiesSays(t *testing.T) {
	t.Parallel()
	const earlier, later = "501", "502"
	for i, tc := range []struct {
		name string
		lack func(run *contracts.CIObservation)
	}{
		{"with its link and suite under each name", func(*contracts.CIObservation) {}},
		{"without its link under its new name", func(run *contracts.CIObservation) { run.URL = "" }},
		{"without its suite under its new name", func(run *contracts.CIObservation) { run.SuiteID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			renamed := func(h head, id uint64, suite, conclusion, before, after string) contracts.CIObservation {
				r.record(postedReport(h, "report", id, suite, conclusion, before))
				run := postedReport(h, "test", id, suite, conclusion, after)
				tc.lack(&run)
				return run
			}
			failedJob := missedHead(4800 + i)
			r.attempt(failedJob, earlier, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(failedJob, "test", 100, earlier, "failure", "01:00", "02:00"), completedSuite(failedJob, earlier, 1, "2026-11-19T15:03:00Z"))
			r.attempt(failedJob, later, 1, "2026-11-19T15:10:00Z")
			r.record(concludedRun(failedJob, "build", 200, later, "success", "10:10", "11:00"), renamed(failedJob, 201, later, "success", "11:10", "11:20"),
				completedSuite(failedJob, later, 2, "2026-11-19T15:12:00Z"))
			sum := r.wantSettled(failedJob, 1, RunCounts{Passed: 2, Failed: 1}, "a job's failure above a later posted pass of its name")
			if held := listedRuns(sum)[201]; held.URL == "" || held.CheckSuiteID != later {
				t.Fatalf("the event lists the renamed run as %+v, without what its other copy knows", held)
			}

			failedReport := missedHead(4810 + i)
			r.attempt(failedReport, earlier, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(failedReport, "build", 100, earlier, "success", "01:00", "02:00"), renamed(failedReport, 101, earlier, "failure", "02:10", "02:20"),
				completedSuite(failedReport, earlier, 2, "2026-11-19T15:03:00Z"))
			r.attempt(failedReport, later, 1, "2026-11-19T15:10:00Z")
			r.record(concludedRun(failedReport, "test", 201, later, "success", "10:10", "11:00"), completedSuite(failedReport, later, 1, "2026-11-19T15:12:00Z"))
			r.wantSettled(failedReport, 2, RunCounts{Passed: 2, Failed: 1}, "a posted failure below a later job of its name")

			emptySuite := missedHead(4820 + i)
			r.attempt(emptySuite, earlier, 1, "2026-11-19T15:00:00Z")
			r.record(renamed(emptySuite, 101, earlier, "success", "02:00", "02:10"),
				suiteObservation(emptySuite, earlier, contracts.GithubActionsAppID, "completed", "startup_failure", "2026-11-19T15:03:00Z"))
			for _, h := range []head{failedJob, failedReport, emptySuite} {
				st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				for range 50 {
					if !SettlementReady(st) {
						t.Fatalf("one read of the record of #%s calls it not ready, want it ready at each read", h.number)
					}
				}
			}
		})
	}
}

func TestARerunReplacesAJobThatTwoNamesHold(t *testing.T) {
	t.Parallel()
	const suite = "501"
	r, h := newMissedRig(t), missedHead(4830)
	r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(h, "lint", 101, suite, "failure", "01:00", "02:00"))
	r.record(concludedRun(h, "vet", 101, suite, "failure", "01:00", "02:30"), completedSuite(h, suite, 1, "2026-11-19T15:03:00Z"))
	r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
	r.job(h, 201, 2)
	r.job(h, 202, 2)
	r.record(concludedRun(h, "lint", 201, suite, "skipped", "05:10", "05:20"), concludedRun(h, "vet", 202, suite, "skipped", "05:10", "05:20"))
	r.attemptEnds(h, suite, 2, "2026-11-19T15:05:30Z")
	r.record(completedSuite(h, suite, 2, "2026-11-19T15:05:30Z"))
	if sum := r.wantSettled(h, 1, RunCounts{Skipped: 2}, "a rerun that skipped both names of a job"); !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
		t.Fatalf("runs %v are replaced, want job 101", sum.SupersededRunIDs)
	}
}

func TestPostedRunsWithNoSuiteReplaceNothing(t *testing.T) {
	t.Parallel()
	r := newMissedRig(t)
	for i, names := range [][]string{{"test"}, {"test", "lint"}} {
		h, passed := missedHead(4840+i), 0
		for n, name := range names {
			r.record(postedReport(h, name, 101, "", "failure", fmt.Sprintf("1%d:00", n)))
		}
		for n, name := range names {
			r.record(postedReport(h, name, 102+uint64(n), "", "success", "20:00"))
			passed++
		}
		if sum := r.wantSettled(h, i+1, RunCounts{Passed: passed, Failed: 1}, "posted runs whose suite nobody recorded"); len(sum.SupersededRunIDs) > 0 {
			t.Fatalf("runs %v are replaced, though no suite says that the runs of %v belong together", sum.SupersededRunIDs, names)
		}
	}
}

func TestARunWithNoLinkInAnyCopyReplacesNothingAndIsNotReplaced(t *testing.T) {
	t.Parallel()
	const earlier, later = "501", "502"
	r := newMissedRig(t)
	unlinked := func(h head, name string, id uint64, suite, conclusion, at string) contracts.CIObservation {
		run := postedReport(h, name, id, suite, conclusion, at)
		run.URL = ""
		return run
	}
	wantUnresolved := func(h head, published int, id uint64, want RunCounts, why string) {
		t.Helper()
		if sum := r.wantSettled(h, published, want, why); listedRuns(sum)[id].Disposition != dispositionUnresolved || len(sum.SupersededRunIDs) > 0 {
			t.Fatalf("%s: the event lists %+v with %v replaced, want run %d unresolved and none replaced", why, sum.CheckRunDetails, sum.SupersededRunIDs, id)
		}
	}

	pass := missedHead(4850)
	r.attempt(pass, earlier, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(pass, "lint", 100, earlier, "failure", "01:00", "02:00"), completedSuite(pass, earlier, 1, "2026-11-19T15:03:00Z"))
	r.attempt(pass, later, 1, "2026-11-19T15:10:00Z")
	r.record(concludedRun(pass, "build", 200, later, "success", "10:10", "11:00"), unlinked(pass, "lint", 201, later, "success", "11:10"), completedSuite(pass, later, 2, "2026-11-19T15:12:00Z"))
	wantUnresolved(pass, 1, 201, RunCounts{Passed: 1, Failed: 1, Unresolved: 1}, "a pass with no link above an earlier workflow run's failed job")

	failure := missedHead(4851)
	r.attempt(failure, earlier, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(failure, "build", 100, earlier, "success", "01:00", "02:00"), unlinked(failure, "test", 101, earlier, "failure", "02:10"), completedSuite(failure, earlier, 2, "2026-11-19T15:03:00Z"))
	r.attempt(failure, later, 1, "2026-11-19T15:10:00Z")
	r.record(concludedRun(failure, "test", 201, later, "success", "10:10", "11:00"), completedSuite(failure, later, 1, "2026-11-19T15:12:00Z"))
	wantUnresolved(failure, 2, 101, RunCounts{Passed: 2, Unresolved: 1}, "a failure with no link below a later workflow run's job")

	rerun := missedHead(4852)
	r.attempt(rerun, earlier, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(rerun, "build", 100, earlier, "success", "01:00", "02:00"), unlinked(rerun, "report", 101, earlier, "failure", "02:10"), completedSuite(rerun, earlier, 2, "2026-11-19T15:03:00Z"))
	r.attempt(rerun, earlier, 2, "2026-11-19T15:05:00Z")
	r.job(rerun, 201, 2)
	r.record(concludedRun(rerun, "build", 201, earlier, "success", "05:10", "07:00"))
	r.attemptEnds(rerun, earlier, 2, "2026-11-19T15:08:00Z")
	r.record(completedSuite(rerun, earlier, 1, "2026-11-19T15:08:00Z"))
	sum := r.wantSettled(rerun, 3, RunCounts{Passed: 1, Unresolved: 1}, "a failure with no link below a rerun of its suite")
	if listedRuns(sum)[101].Disposition != dispositionUnresolved || !slices.Equal(sum.SupersededRunIDs, []uint64{100}) {
		t.Fatalf("the event lists %+v with %v replaced, want run 101 unresolved and job 100 replaced", sum.CheckRunDetails, sum.SupersededRunIDs)
	}
}

func TestARunWithNoLinkKeepsItsSuiteFromReplacingAnother(t *testing.T) {
	t.Parallel()
	const earlier, later = "501", "502"
	for i, tc := range []struct {
		name, conclusion, started string
	}{
		{"skipped", "skipped", "2026-11-19T15:10:30Z"},
		{"passed with no start", "success", ""},
		{"passed with a start before the failure", "success", "2026-11-19T15:00:30Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4860+i)
			r.attempt(h, earlier, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(h, "test", 100, earlier, "success", "01:00", "01:30"), concludedRun(h, "test", 101, earlier, "failure", "01:00", "02:00"), completedSuite(h, earlier, 2, "2026-11-19T15:03:00Z"))
			r.attempt(h, later, 1, "2026-11-19T15:10:00Z")
			unlinked := concludedRun(h, "test", 202, later, tc.conclusion, "10:30", "10:40")
			unlinked.URL, unlinked.StartedAt = "", tc.started
			r.record(concludedRun(h, "test", 201, later, "success", "10:10", "11:00"), unlinked, completedSuite(h, later, 2, "2026-11-19T15:12:00Z"))
			sum := r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1, Unresolved: 1}, "a later workflow run with a pass and a run with no link")
			if len(sum.SupersededRunIDs) > 0 || listedRuns(sum)[101].Conclusion != "failure" {
				t.Fatalf("the event lists %+v with %v replaced, want failed job 101 and none replaced", sum.CheckRunDetails, sum.SupersededRunIDs)
			}
		})
	}
}

func TestAJobWithNoLinkIsKnownByItsAttempt(t *testing.T) {
	t.Parallel()
	const suite = "501"
	r, h := newMissedRig(t), missedHead(4870)
	r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
	r.job(h, 102, 2)
	unended := actionsRun(h, "test", 102, suite, "2026-11-19T15:05:10Z", "")
	unended.URL = ""
	r.record(unended)
	r.attempt(h, suite, 3, "2026-11-19T15:20:00Z")
	r.job(h, 103, 3)
	r.record(concludedRun(h, "test", 103, suite, "success", "20:10", "21:00"))
	r.attemptEnds(h, suite, 3, "2026-11-19T15:22:00Z")
	r.record(completedSuite(h, suite, 1, "2026-11-19T15:22:00Z"))
	if sum := r.wantSettled(h, 1, RunCounts{Passed: 1}, "a whole attempt 3 above an unended job of attempt 2 with no link"); !slices.Equal(sum.SupersededRunIDs, []uint64{102}) {
		t.Fatalf("runs %v are replaced, want job 102 of attempt 2", sum.SupersededRunIDs)
	}
}

func TestAJobWithTwoNamesKeepsTheAttemptThatOneCopyHas(t *testing.T) {
	t.Parallel()
	const suite = "501"
	for i, names := range [][2]string{{"lint", "vet"}, {"vet", "lint"}} {
		r, h := newMissedRig(t), missedHead(4880+i)
		r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
		listed := concludedRun(h, names[1], 101, suite, "success", "05:10", "06:00")
		listed.RunAttempt = 2
		r.record(concludedRun(h, names[0], 101, suite, "success", "05:10", "06:00"))
		r.record(listed, completedSuite(h, suite, 1, "2026-11-19T15:06:10Z"))
		r.attemptEnds(h, suite, 2, "2026-11-19T15:06:10Z")
		r.wantSettled(h, 1, RunCounts{Passed: 1}, fmt.Sprintf("a job of attempt 2 under the names %v, the attempt with the second", names))
	}
}

func TestARunTakesWhatItLacksFromTheRowsBesideTheRunList(t *testing.T) {
	t.Parallel()
	const posted = "https://github.com/example-org/example-repo/runs/101"
	st := State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA, RunsWhole: true,
		Checks: map[string]Check{
			"report": {CheckRunID: 104, AppID: contracts.GithubActionsAppID, SuiteID: "502", URL: "https://github.com/example-org/example-repo/runs/104", Status: "in_progress", ObservedAt: "2026-11-19T15:20:00Z",
				Concluded: ConcludedRun{CheckRunID: 101, Conclusion: "failure", URL: posted, ObservedAt: "2026-11-19T15:10:00Z"}},
			"deploy": {CheckRunID: 105, URL: "https://example.org/105", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:10:00Z"},
		},
		Runs:        map[string][]Check{"report": {{CheckRunID: 101, AppID: contracts.GithubActionsAppID, SuiteID: "501", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:10:00Z"}}},
		ChecksByApp: map[string]map[string]AppRun{"deploy": {reportedApp: {CheckRunID: 105, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:10:00Z"}}},
	}
	sum := SummaryOf(st)
	if want := (RunCounts{Failed: 2, Running: 1}); *sum.RunCounts != want {
		t.Fatalf("the report counts %+v, want %+v: the link of run 101 and the App of run 105 stand in the rows", *sum.RunCounts, want)
	}
	if runs := listedRuns(sum); runs[101].URL != posted || fmt.Sprint(runs[105].AppID) != reportedApp {
		t.Fatalf("the report lists %+v, want run 101 with its link and run 105 with its App", sum.CheckRunDetails)
	}
}

func TestARenamedRunWithAnUndatedResultIsUnresolved(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	another := func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation {
		return appRunAt(h, name, id, reportedApp, conclusion, at)
	}
	jobAt := func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation {
		run := postedRunAt(h, name, id, conclusion, at)
		run.URL = fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/70/job/%d", id)
		return run
	}
	for _, kind := range []struct {
		name string
		run  func(h head, name string, id uint64, conclusion, at string) contracts.CIObservation
	}{{"a run of another App", another}, {"a run that a workflow posted", postedRunAt}, {"a job", jobAt}} {
		for _, tc := range []struct {
			name, conclusion, started string
			want                      RunCounts
		}{
			{"queued again with no time", "", "", RunCounts{Unresolved: 1}},
			{"a failure that started before the pass ended", "failure", "2026-11-19T15:10:00Z", RunCounts{Unresolved: 1}},
			{"a failure with no time", "failure", "", RunCounts{Unresolved: 1}},
			{"a failure that started after the pass ended", "failure", "2026-11-19T15:30:00Z", RunCounts{Failed: 1}},
			{"a pass that started before the pass ended", "success", "2026-11-19T15:10:00Z", RunCounts{Passed: 1}},
		} {
			for _, undatedFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, the undated result first %t", kind.name, tc.name, undatedFirst), func(t *testing.T) {
					st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
					undated := kind.run(h, "lint", 101, tc.conclusion, "15:20")
					undated.CompletedAt, undated.StartedAt, undated.ObservedAt = "", tc.started, tc.started
					if tc.conclusion == "" {
						undated.Status = "queued"
					}
					results := []contracts.CIObservation{kind.run(h, "test", 101, "success", "15:20"), undated}
					if undatedFirst {
						slices.Reverse(results)
					}
					s := &Store{clock: clock.Real()}
					for _, result := range results {
						s.applyCheckRun(&st, result)
					}
					if sum := SummaryOf(st); *sum.RunCounts != tc.want || saysIncomplete(sum) != (tc.want.Unresolved > 0) {
						t.Fatalf("the report counts %+v, incomplete %t; want %+v, incomplete only with an unresolved run", *sum.RunCounts, saysIncomplete(sum), tc.want)
					}
				})
			}
		}
	}
}

func TestAJobReplacesAcrossWorkflowRunsOnlyWhereTheTimesShowItsName(t *testing.T) {
	t.Parallel()
	const earlier, later = "501", "502"
	for i, tc := range []struct {
		name            string
		failed, passed  []string
		dated, replaced bool
	}{
		{"the failed job left the name of the passed one, at one time", []string{"test", "lint"}, []string{"test"}, false, false},
		{"the failed job took the name of the passed one, at one time", []string{"lint", "test"}, []string{"test"}, false, false},
		{"the passed job left the name of the failed one, at one time", []string{"test"}, []string{"test", "lint"}, false, false},
		{"the passed job took the name of the failed one, at one time", []string{"test"}, []string{"lint", "test"}, false, false},
		{"the failed job left the name of the passed one while it ran", []string{"test", "lint"}, []string{"test"}, true, false},
		{"the failed job took the name of the passed one while it ran", []string{"lint", "test"}, []string{"test"}, true, true},
		{"the passed job left the name of the failed one while it ran", []string{"test"}, []string{"test", "lint"}, true, false},
		{"the passed job took the name of the failed one while it ran", []string{"test"}, []string{"lint", "test"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4750+i)
			record := func(names []string, id uint64, suite, conclusion, started, ended string) {
				for n, name := range names {
					run := concludedRun(h, name, id, suite, conclusion, started, ended)
					if tc.dated && n < len(names)-1 {
						run = actionsRun(h, name, id, suite, run.StartedAt, "")
					}
					r.record(run)
				}
			}
			r.attempt(h, earlier, 1, "2026-11-19T15:00:00Z")
			record(tc.failed, 100, earlier, "failure", "01:00", "02:00")
			r.record(completedSuite(h, earlier, 1, "2026-11-19T15:03:00Z"))
			r.attempt(h, later, 1, "2026-11-19T15:10:00Z")
			record(tc.passed, 201, later, "success", "10:10", "11:00")
			r.record(completedSuite(h, later, 1, "2026-11-19T15:12:00Z"))
			want, replaced := RunCounts{Passed: 1, Failed: 1}, []uint64(nil)
			if tc.replaced {
				want, replaced = RunCounts{Passed: 1}, []uint64{100}
			}
			if sum := r.wantSettled(h, 1, want, "two workflow runs with a renamed job"); !slices.Equal(sum.SupersededRunIDs, replaced) {
				t.Fatalf("runs %v are replaced, want %v", sum.SupersededRunIDs, replaced)
			}
		})
	}
	t.Run("a skipped run with no link may stand beside the passed job", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4760)
		r.attempt(h, earlier, 1, "2026-11-19T15:00:00Z")
		r.record(concludedRun(h, "test", 100, earlier, "failure", "01:00", "02:00"), completedSuite(h, earlier, 1, "2026-11-19T15:03:00Z"))
		r.attempt(h, later, 1, "2026-11-19T15:10:00Z")
		r.record(concludedRun(h, "test", 201, later, "success", "10:10", "11:00"))
		for _, name := range []string{"vet", "test"} {
			run := concludedRun(h, name, 202, later, "skipped", "10:30", "10:30")
			run.URL = ""
			r.record(run)
		}
		r.record(completedSuite(h, later, 2, "2026-11-19T15:12:00Z"))
		r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 1, Unresolved: 1}, "a skipped run that may be a job named test")
	})
	for i, renamed := range []string{earlier, later} {
		t.Run("a rerun already replaced the renamed job of run "+renamed, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4761+i)
			record := func(suite string, minute int, job uint64, conclusion string) {
				at := func(after int) string { return fmt.Sprintf("%02d:00", minute+after) }
				whole := func(after int) string { return "2026-11-19T15:" + at(after) + "Z" }
				r.attempt(h, suite, 1, whole(0))
				if suite == renamed {
					for _, name := range []string{"test", "lint"} {
						r.record(concludedRun(h, name, job, suite, "failure", at(1), at(2)))
					}
					r.attemptEnds(h, suite, 1, whole(3))
					minute, job = minute+5, job+1
					r.attempt(h, suite, 2, whole(0))
					r.job(h, job, 2)
				}
				r.record(concludedRun(h, "test", job, suite, conclusion, at(1), at(2)))
				if suite == renamed {
					r.attemptEnds(h, suite, 2, whole(3))
				}
				r.record(completedSuite(h, suite, 1, whole(3)))
			}
			record(earlier, 0, 100, "failure")
			record(later, 20, 200, "success")
			replaced := map[string][]uint64{earlier: {100, 101}, later: {100, 200}}[renamed]
			if sum := r.wantSettled(h, 1, RunCounts{Passed: 1}, "a renamed job that its own rerun replaced"); !slices.Equal(sum.SupersededRunIDs, replaced) {
				t.Fatalf("runs %v are replaced, want %v", sum.SupersededRunIDs, replaced)
			}
		})
	}
}

func TestAJobWithNoKnownLastNameCountsUnderEachOfItsNames(t *testing.T) {
	t.Parallel()
	type job struct {
		id         uint64
		suite      string
		names      []string
		conclusion string
		noApp      bool
	}
	both := []string{"test", "lint"}
	for i, tc := range []struct {
		name     string
		jobs     []job
		want     RunCounts
		replaced []uint64
	}{
		{"a later run passed both of its names", []job{{101, "501", both, "failure", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", []string{"lint"}, "success", false}}, RunCounts{Passed: 2}, []uint64{101}},
		{"a later run passed both of its names, and it never ended", []job{{101, "501", both, "", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", []string{"lint"}, "success", false}}, RunCounts{Passed: 2}, []uint64{101}},
		{"a later run passed one of its names", []job{{101, "501", both, "failure", false}, {201, "502", []string{"test"}, "success", false}}, RunCounts{Passed: 1, Failed: 1}, nil},
		{"a later run passed both of its names and skipped one of them too", []job{{101, "501", both, "failure", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", []string{"lint"}, "success", false}, {203, "502", []string{"lint"}, "skipped", false}}, RunCounts{Passed: 2, Failed: 1, Skipped: 1}, nil},
		{"it passed beside the job that passed", []job{{100, "501", []string{"test"}, "failure", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", both, "success", false}}, RunCounts{Passed: 2}, []uint64{100}},
		{"it was skipped beside the job that passed", []job{{100, "501", []string{"test"}, "failure", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", both, "skipped", false}}, RunCounts{Passed: 1, Failed: 1, Skipped: 1}, nil},
		{"it passed in a run whose workflow is not known", []job{{100, "501", []string{"test"}, "failure", false}, {201, "502", []string{"test"}, "success", false}, {301, "503", both, "success", false}}, RunCounts{Unresolved: 3}, nil},
		{"it passed beside the job that passed, with no recorded App", []job{{100, "501", []string{"test"}, "failure", false}, {201, "502", []string{"test"}, "success", false}, {202, "502", both, "success", true}}, RunCounts{Unresolved: 3}, nil},
		{"it passed beside another job in a run whose attempt is not known", []job{{201, "503", []string{"test"}, "success", false}, {202, "503", both, "success", false}}, RunCounts{Unresolved: 2}, nil},
	} {
		for n, called := range bothOrdersOfTwoNames {
			t.Run(fmt.Sprintf("%s, test called %s", tc.name, called["test"]), func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(8900+2*i+n)
				count := map[string]int{}
				for n, job := range tc.jobs {
					minute := map[string]int{"501": 0, "502": 10, "503": 20}[job.suite]
					if job.noApp {
						count[job.suite]--
					}
					if count[job.suite]++; count[job.suite] == 1 && job.suite != "503" {
						r.attempt(h, job.suite, 1, fmt.Sprintf("2026-11-19T15:%02d:00Z", minute))
					}
					for _, name := range job.names {
						run := concludedRun(h, called[name], job.id, job.suite, job.conclusion, fmt.Sprintf("%02d:%02d", minute+1, n), fmt.Sprintf("%02d:00", minute+5))
						if job.conclusion == "" {
							run = actionsRun(h, called[name], job.id, job.suite, run.StartedAt, "")
						}
						if job.noApp {
							run.AppID = ""
						}
						r.record(run)
					}
				}
				for suite, minute := range map[string]string{"501": "06", "502": "16", "503": "26"} {
					if count[suite] > 0 {
						r.record(completedSuite(h, suite, count[suite], "2026-11-19T15:"+minute+":00Z"))
					}
				}
				sum := r.wantSettled(h, 1, tc.want, "a job named test and lint at one time")
				if !slices.Equal(sum.SupersededRunIDs, tc.replaced) || saysIncomplete(sum) != (tc.want.Unresolved > 0) {
					t.Fatalf("runs %v are replaced, incomplete %t; want %v, incomplete only with an unresolved run", sum.SupersededRunIDs, saysIncomplete(sum), tc.replaced)
				}
			})
		}
	}
}

var bothOrdersOfTwoNames = []map[string]string{{"test": "test", "lint": "lint"}, {"test": "lint", "lint": "test"}}

func TestAJobWithNoKnownLastNameHasTheStartOfEachName(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name       string
		test, lint string
		want       RunCounts
		replaced   []uint64
	}{
		{"it started as test before the failed job", "02:00", "07:00", RunCounts{Passed: 2, Failed: 1}, nil},
		{"it started as test after the failed job", "07:00", "02:00", RunCounts{Passed: 2}, []uint64{100}},
		{"its start as test is not recorded", "", "07:00", RunCounts{Passed: 2}, []uint64{100}},
	} {
		for n, called := range bothOrdersOfTwoNames {
			t.Run(fmt.Sprintf("%s, test called %s", tc.name, called["test"]), func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(8940+2*i+n)
				r.attempt(h, "501", 1, "2026-11-19T15:00:00Z")
				r.attempt(h, "502", 1, "2026-11-19T15:01:00Z")
				r.record(concludedRun(h, called["test"], 100, "501", "failure", "05:00", "05:30"))
				r.record(completedSuite(h, "501", 1, "2026-11-19T15:12:00Z"))
				r.record(concludedRun(h, called["test"], 201, "502", "success", "06:00", "09:00"))
				for name, started := range map[string]string{"test": tc.test, "lint": tc.lint} {
					run := concludedRun(h, called[name], 202, "502", "success", started, "10:00")
					if started == "" {
						run.StartedAt = ""
					}
					r.record(run)
				}
				r.record(completedSuite(h, "502", 2, "2026-11-19T15:12:30Z"))
				if sum := r.wantSettled(h, 1, tc.want, "a job with one start under each of its names"); !slices.Equal(sum.SupersededRunIDs, tc.replaced) {
					t.Fatalf("runs %v are replaced, want %v", sum.SupersededRunIDs, tc.replaced)
				}
			})
		}
	}
}

func TestAnEndedJobWithNoResultLeavesNoneOfItsNamesPassed(t *testing.T) {
	t.Parallel()
	for n, called := range bothOrdersOfTwoNames {
		t.Run("test called "+called["test"], func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(8950+n)
			r.attempt(h, "501", 1, "2026-11-19T15:00:00Z")
			r.attemptEnds(h, "501", 1, "2026-11-19T15:05:00Z")
			r.attempt(h, "501", 2, "2026-11-19T15:10:00Z")
			r.job(h, 103, 2)
			for _, name := range []string{"test", "lint"} {
				r.record(actionsRun(h, called[name], 103, "501", "2026-11-19T15:11:00Z", ""))
			}
			r.attempt(h, "502", 1, "2026-11-19T15:10:00Z")
			r.record(concludedRun(h, called["test"], 104, "502", "success", "11:30", "12:00"))
			r.record(completedSuite(h, "502", 1, "2026-11-19T15:14:00Z"))
			r.record(completedSuite(h, "501", 1, "2026-11-19T15:15:00Z"))
			r.attemptEnds(h, "501", 2, "2026-11-19T15:15:00Z")
			sum := r.wantSettled(h, 1, RunCounts{Passed: 1, Running: 1}, "a job of an ended rerun with two names and no result")
			for _, run := range sum.CheckRuns {
				if run.Conclusion != "" {
					t.Fatalf("check_runs gives %s the conclusion %q, want none: job 103 can have that name", run.Name, run.Conclusion)
				}
			}
			if len(sum.Passed.Checks) > 0 {
				t.Fatalf("the names %v count as passed, want none: job 103 can have each of them", sum.Passed.Checks)
			}
		})
	}
}

func TestARenameThatReplacesAReportedFailureSettlesTheHeadAgain(t *testing.T) {
	t.Parallel()
	const app = "271000"
	for n, called := range bothOrdersOfTwoNames {
		t.Run("test called "+called["test"], func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(8960+n)
			r.record(appRunAt(h, called["test"], 101, app, "failure", "15:10"))
			r.record(appRunAt(h, called["lint"], 102, app, "success", "15:20"))
			r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 1}, "a failure beside a check that passed")
			renamed := appRunAt(h, called["lint"], 101, app, "failure", "15:15")
			r.record(renamed)
			sum := r.wantSettled(h, 2, RunCounts{Passed: 1}, "the failure ended again under the name that a newer run passed")
			if !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("runs %v are replaced, want run 101", sum.SupersededRunIDs)
			}
			r.record(renamed)
			r.wantSettled(h, 2, RunCounts{Passed: 1}, "the same fact again")
		})
	}
}

func TestAReplacedFailureThatIsCurrentAgainSettlesTheHeadAgain(t *testing.T) {
	t.Parallel()
	const app = "271000"
	for n, called := range bothOrdersOfTwoNames {
		t.Run("test called "+called["test"], func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(8970+n)
			started := appRunAt(h, called["lint"], 102, app, "", "15:03")
			started.Status, started.CompletedAt = "in_progress", ""
			ended := appRunAt(h, called["test"], 102, app, "success", "15:06")
			ended.AppID = ""
			r.record(appRunAt(h, called["test"], 101, app, "failure", "15:02"), started, appRunAt(h, called["lint"], 103, app, "success", "15:05"), ended)
			sum := r.wantSettled(h, 1, RunCounts{Passed: 2}, "a newer run ended under the name of the failure")
			if !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("runs %v are replaced, want run 101", sum.SupersededRunIDs)
			}
			late := appRunAt(h, called["lint"], 102, app, "success", "15:06")
			r.record(late)
			sum = r.wantSettled(h, 2, RunCounts{Passed: 2, Failed: 1}, "a late copy gives the newer run another name at the same time")
			if len(sum.SupersededRunIDs) > 0 {
				t.Fatalf("runs %v are replaced, want none", sum.SupersededRunIDs)
			}
			r.record(late)
			r.wantSettled(h, 2, RunCounts{Passed: 2, Failed: 1}, "the same fact again")
		})
	}
}

func TestARepeatOfAnOlderResultIsNoNewsOnceTheNewerRunLostItsOwn(t *testing.T) {
	t.Parallel()
	const app = "271000"
	type step struct {
		id        uint64
		state, at string
	}
	both := []step{{101, "success", "15:02"}, {102, "success", "15:03"}}
	skipped := step{102, "skipped", "15:06"}
	passed := []ConcludedRunRef{{Name: "test", ID: 101, Conclusion: "success", Group: "passed"}}
	failed := []ConcludedRunRef{{Name: "test", ID: 100, Conclusion: "failure", Group: "failed"}}
	for n, tc := range []struct {
		name        string
		first, then []step
		kept        []ConcludedRunRef
		unlinked    bool
		packed      bool
	}{
		{name: "the newer run is reset before it is skipped", first: both, then: []step{{102, "queued", "15:04"}, {102, "in_progress", "15:05"}, skipped}, kept: passed},
		{name: "the newer run is skipped at once", first: both, then: []step{skipped}, kept: passed},
		{name: "the repeat has no link", first: both, then: []step{{102, "in_progress", "15:04"}, skipped}, kept: passed, unlinked: true},
		{name: "the record is packed", first: both, then: []step{{102, "in_progress", "15:04"}, skipped}, kept: passed, packed: true},
		{name: "the older run is reset too", first: both, then: []step{{101, "in_progress", "15:04"}, skipped}},
		{name: "the older run is skipped too", first: append(both[:2:2], skipped), then: []step{{101, "skipped", "15:07"}}},
		{name: "the older run is skipped after a newer one that never had a result", first: []step{both[0], skipped}, then: []step{{101, "skipped", "15:07"}}},
		{name: "the older run is skipped too, and one before it failed", first: append([]step{{100, "failure", "15:01"}}, both[0], both[1], skipped), then: []step{{101, "skipped", "15:07"}}, kept: failed},
		{name: "the older run is skipped too, and the failure before it comes last", first: append(both[:2:2], skipped), then: []step{{101, "skipped", "15:07"}, {100, "failure", "15:01"}}, kept: failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(9010+n)
			others := 0
			if tc.packed {
				var runs []contracts.CIObservation
				for i := range 260 {
					run := appRunAt(h, "deploy", uint64(201+i), app, "success", "15:01")
					run.URL = "https://example.com/" + strings.Repeat("x", 1400)
					runs = append(runs, run)
				}
				recordAtOnce(t, r.store, h, runs)
				others = 1
			}
			observed := func(s step) contracts.CIObservation {
				run := appRunAt(h, "test", s.id, app, s.state, s.at)
				run.URL = fmt.Sprintf("https://example.com/runs/%d", s.id)
				if s.state == "queued" || s.state == "in_progress" {
					run.Status, run.Conclusion, run.CompletedAt = s.state, "", ""
				}
				return run
			}
			for _, s := range tc.first {
				r.record(observed(s))
			}
			before := RunCounts{Passed: 1 + others}
			if tc.first[len(tc.first)-1] == skipped {
				before = RunCounts{Passed: others, Skipped: 1}
			}
			r.wantSettled(h, 1, before, "the first steps")
			for _, s := range tc.then {
				r.record(observed(s))
			}
			told := r.wantSettled(h, 2, RunCounts{Passed: others, Skipped: 1}, "no result is left of the newer run")
			wantStoredPacked(t, r.store, h, tc.packed)
			if !slices.Equal(told.ConcludedRuns, tc.kept) {
				t.Errorf("the settlement keeps %+v as the older results, want %+v", told.ConcludedRuns, tc.kept)
			}
			repeat := observed(both[0])
			if tc.unlinked {
				repeat.URL = ""
			}
			r.record(repeat)
			r.wantSettled(h, 2, RunCounts{Passed: others, Skipped: 1}, "the older run's first result again")
		})
	}
}

func TestAnOlderResultOutlivesAStaleRowOfItsRun(t *testing.T) {
	t.Parallel()
	const app = "271000"
	r, h := newMissedRig(t), missedHead(9030)
	r.record(appRunAt(h, "test", 101, app, "success", "15:02"), appRunAt(h, "test", 102, app, "skipped", "15:06"))
	started := appRunAt(h, "test", 101, app, "", "15:01")
	started.Status, started.CompletedAt = "in_progress", ""
	r.put(h, func(st *State) {
		row := &st.Runs["test"][0]
		row.Status, row.Conclusion, row.CompletedAt, row.ObservedAt = "in_progress", "", "", started.ObservedAt
	})
	r.record(started)
	st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if kept := st.Checks["test"].Concluded; kept.CheckRunID != 101 || kept.Conclusion != "success" {
		t.Errorf("after the older run's start came again the check keeps %+v, want the pass of run 101", kept)
	}
	if row := st.Runs["test"][0]; row.CheckRunID != 101 || row.Conclusion != "success" {
		t.Errorf("the row of the older run is %+v, want the pass that the check kept", row)
	}
}

func TestALaterCopyOfAnEarlierBuildsOlderResultIsNoNews(t *testing.T) {
	t.Parallel()
	const app = "271000"
	for n, tc := range []struct {
		name string
		take func(*missedRig, head, []contracts.CIObservation)
	}{
		{name: "the older run's first result again", take: func(r *missedRig, _ head, runs []contracts.CIObservation) { r.record(runs[0]) }},
		{name: "the older run's later result again", take: func(r *missedRig, _ head, runs []contracts.CIObservation) { r.record(runs[2]) }},
		{name: "a listing of the commit", take: func(r *missedRig, h head, runs []contracts.CIObservation) {
			listing := HeadListing{Runs: []contracts.CIObservation{runs[2], runs[3]}}
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(r.t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, listing); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(9040+n)
			runs := []contracts.CIObservation{
				appRunAt(h, "test", 101, app, "success", "15:01"), appRunAt(h, "test", 102, app, "success", "15:02"),
				appRunAt(h, "test", 101, app, "success", "15:03"), appRunAt(h, "test", 102, app, "skipped", "15:04"),
			}
			r.record(runs...)
			r.put(h, func(st *State) {
				check := st.Checks["test"]
				check.Concluded.ObservedAt = runs[0].ObservedAt
				st.Checks["test"] = check
			})
			told := r.wantSettled(h, 1, RunCounts{Skipped: 1}, "the earlier build's record")
			if want := []ConcludedRunRef{{Name: "test", ID: 101, Conclusion: "success", Group: "passed"}}; !slices.Equal(told.ConcludedRuns, want) {
				t.Fatalf("the settlement keeps %+v as the older results, want %+v", told.ConcludedRuns, want)
			}
			r.put(h, func(st *State) { st.SettledHash = st.Hash() })
			tc.take(r, h, runs)
			r.wantSettled(h, 1, RunCounts{Skipped: 1}, tc.name)
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if kept := st.Checks["test"].Concluded; kept.CheckRunID != 101 || kept.Conclusion != "success" || kept.ObservedAt != runs[2].ObservedAt {
				t.Errorf("the check keeps %+v, want the pass of run 101 at its later time", kept)
			}
			if !st.VerifiedSettlementStands() {
				t.Error("the record lost its verified settlement, want it kept")
			}
		})
	}
}

func TestAMarkOnAReplacedMergeCheckSettlesNothingAgain(t *testing.T) {
	t.Parallel()
	s := &Store{clock: clock.Real()}
	run := func(id checkRunID, conclusion, at string) Check {
		return Check{Name: checknames.MergeWindowCheck, CheckRunID: id, AppID: "271000", Status: "completed", Conclusion: conclusion, StartedAt: at, CompletedAt: at, ObservedAt: at}
	}
	older, newer := run(1, "failure", "2026-11-19T15:01:00Z"), run(2, "success", "2026-11-19T15:02:00Z")
	st := State{RunsWhole: true, SettledEmitted: true, Checks: map[string]Check{newer.Name: newer}, Runs: map[string][]Check{newer.Name: {older, newer}}}
	before := s.evidenceOf(st)
	if !slices.Equal(before.replaced, []checkRunID{1}) {
		t.Fatalf("runs %v are replaced, want run 1", before.replaced)
	}
	st.Runs[newer.Name][0].MergeWindow = true
	if s.rearmChangedReport(&st, before); !st.SettledEmitted {
		t.Fatal("the mark of a replaced merge check arms the head again, want nothing")
	}
}

func TestANameThatTheTimesShowToBeEarlierIsNotTheLast(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	running := func(name string, id uint64, at string) contracts.CIObservation {
		run := postedRunAt(h, name, id, "", at)
		run.Status, run.CompletedAt = "in_progress", ""
		return run
	}
	ended := func(name string, id uint64, conclusion, at string) contracts.CIObservation {
		return postedRunAt(h, name, id, conclusion, at)
	}
	both := []contracts.CIObservation{ended("test", 102, "success", "15:10"), ended("lint", 103, "success", "15:10")}
	for _, tc := range []struct {
		name string
		runs []contracts.CIObservation
		want RunCounts
	}{
		{"it ran as build before it ended as test and as lint", append([]contracts.CIObservation{running("build", 101, "15:01"), ended("test", 101, "failure", "15:05"), ended("lint", 101, "failure", "15:05")}, both...), RunCounts{Passed: 2}},
		{"it ran as build at the time it ended as test and as lint", append([]contracts.CIObservation{running("build", 101, "15:05"), ended("test", 101, "failure", "15:05"), ended("lint", 101, "failure", "15:05")}, both...), RunCounts{Passed: 2}},
		{"the newer run ran as lint at the time it ended as test", []contracts.CIObservation{ended("test", 101, "failure", "15:05"), running("lint", 102, "15:10"), ended("test", 102, "success", "15:10")}, RunCounts{Passed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
			s := &Store{clock: clock.Real()}
			for _, run := range tc.runs {
				s.applyCheckRun(&st, run)
			}
			if sum := SummaryOf(st); *sum.RunCounts != tc.want || !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("the report counts %+v with %v replaced, want %+v with run 101 replaced", *sum.RunCounts, sum.SupersededRunIDs, tc.want)
			}
		})
	}
}

func TestASuiteEndsInTheAttemptThatTheCopiesOfAJobShowTogether(t *testing.T) {
	t.Parallel()
	const suite, at = "501", "2026-11-19T15:36:00Z"
	r, h := newMissedRig(t), missedHead(8930)
	placed := concludedRun(h, "lint", 201, "", "success", "36:00", "36:00")
	placed.RunAttempt = 2
	r.record(placed)
	r.record(concludedRun(h, "test", 201, suite, "success", "36:00", "36:00"))
	r.record(completedSuite(h, suite, 1, at))
	r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
	r.attemptEnds(h, suite, 1, "2026-11-19T15:05:00Z")
	r.attempt(h, suite, 2, at)
	r.attemptEnds(h, suite, 2, at)
	r.wantSettled(h, 1, RunCounts{Passed: 1}, "a rerun whose suite and attempt stand on two copies of its job")
}

func TestTheRowOfAnEarlierCIOKRunGivesItsStart(t *testing.T) {
	t.Parallel()
	const name, app = contracts.CIOKJob, contracts.GithubActionsAppID
	job := func(id checkRunID, suite, conclusion, started, ended string) Check {
		return Check{Name: name, CheckRunID: id, AppID: app, SuiteID: suite, Status: "completed", Conclusion: conclusion, StartedAt: started, CompletedAt: ended, ObservedAt: ended,
			URL: fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/70/job/%d", id)}
	}
	older := job(100, "501", "failure", "", "2026-12-19T01:05:00Z")
	newer := job(200, "502", "success", "2026-12-19T02:10:00Z", "2026-12-19T02:15:00Z")
	newer.BeforeCIOKEnd = CIOKRun{ConcludedRun: older.concludedRun(), StartedAt: "2026-12-19T01:00:00Z"}
	st := State{RunsWhole: true, Checks: map[string]Check{name: newer}, Runs: map[string][]Check{name: {older}}, Suites: map[string]Suite{}, SuiteFacts: map[string]SuiteFacts{}}
	for suite, times := range map[string][2]string{"501": {"2026-12-19T00:59:00Z", "2026-12-19T01:06:00Z"}, "502": {"2026-12-19T02:09:00Z", "2026-12-19T02:16:00Z"}} {
		st.Suites[suite] = Suite{ID: suite, AppID: app, Status: "completed", Conclusion: "success", ObservedAt: times[1], LatestRuns: 1, CompletedAttempt: 1}
		st.SuiteFacts[suite] = SuiteFacts{Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: suite, Attempts: []Attempt{{Number: 1, StartedAt: times[0], EndedAt: times[1]}}}
	}
	if view := projectRuns(st); !slices.Equal(view.superseded, []checkRunID{100}) {
		t.Fatalf("runs %v are replaced, want run 100, whose start only the row beside run 200 holds", view.superseded)
	}
}

func TestAFailedJobOfAMergeCheckNameIsAKnownFailureWhereOnlyItsLinkShowsItsApp(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	for _, name := range []string{checknames.MergeWindowCheck, checknames.MergeBotCheck} {
		for _, newer := range []bool{false, true} {
			st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
			s := &Store{clock: clock.Real()}
			failed := concludedRun(h, name, 101, "501", "failure", "01:00", "02:00")
			failed.AppID, failed.URL = "", "https://github.com/example-org/example-repo/actions/runs/70/job/101"
			s.applyCheckRun(&st, failed)
			if newer {
				s.applyCheckRun(&st, appRunAt(h, name, 102, reportedApp, "success", "15:10"))
			}
			if !knownFailure(st, currentRuns(st)) {
				t.Errorf("the failed job named %s, beside a newer run of another App %t, is no known failure", name, newer)
			}
		}
	}
}

func TestAJobWithNoAppIsKnownByItsAttemptOrItsLink(t *testing.T) {
	t.Parallel()
	for i, known := range []string{"attempt", "link", "read attempt"} {
		t.Run(known, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4775+i)
			r.attempt(h, "501", 2, "2026-11-19T15:00:00Z")
			unended := actionsRun(h, "test", 101, "501", "2026-11-19T15:01:00Z", "")
			unended.AppID = ""
			switch known {
			case "attempt":
				r.job(h, 101, 2)
			case "read attempt":
				unended.RunAttempt = 2
			case "link":
				unended.URL = "https://github.com/example-org/example-repo/actions/runs/70/job/101"
			}
			r.record(unended)
			r.attempt(h, "501", 3, "2026-11-19T15:05:00Z")
			r.job(h, 102, 3)
			r.record(concludedRun(h, "test", 102, "501", "success", "05:10", "06:00"))
			r.attemptEnds(h, "501", 3, "2026-11-19T15:07:00Z")
			r.record(completedSuite(h, "501", 1, "2026-11-19T15:07:00Z"))
			if sum := r.wantSettled(h, 1, RunCounts{Passed: 1}, "a job of a replaced attempt that never ended"); !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("runs %v are replaced, want run 101", sum.SupersededRunIDs)
			}
		})
	}
}

func TestAStartThatOnlyTheFormerNameHasOrdersAJob(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(4780)
	r.attempt(h, "501", 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(h, "test", 100, "501", "failure", "01:00", "02:00"), completedSuite(h, "501", 1, "2026-11-19T15:03:00Z"))
	r.attempt(h, "502", 1, "2026-11-19T15:10:00Z")
	passed := concludedRun(h, "test", 201, "502", "success", "11:00", "12:00")
	passed.StartedAt = ""
	r.record(actionsRun(h, "lint", 201, "502", "2026-11-19T15:11:00Z", ""), passed, completedSuite(h, "502", 1, "2026-11-19T15:12:30Z"))
	if sum := r.wantSettled(h, 1, RunCounts{Passed: 1}, "a failed job below a later one whose start stands under its former name"); !slices.Equal(sum.SupersededRunIDs, []uint64{100}) {
		t.Fatalf("runs %v are replaced, want run 100", sum.SupersededRunIDs)
	}
}

func TestJobsWithNoSuiteShareNoAttempt(t *testing.T) {
	t.Parallel()
	job := func(name string, id checkRunID, attempt int, conclusion string) Check {
		run := Check{Name: name, CheckRunID: id, AppID: contracts.GithubActionsAppID, RunAttempt: attempt, Status: "completed", Conclusion: conclusion,
			URL:       fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/70/job/%d", id),
			StartedAt: "2026-11-19T15:10:00Z", CompletedAt: "2026-11-19T15:20:00Z", ObservedAt: "2026-11-19T15:20:00Z"}
		if conclusion == "" {
			run.Status, run.CompletedAt, run.ObservedAt = "in_progress", "", run.StartedAt
		}
		return run
	}
	for _, tc := range []struct {
		name  string
		older Check
		ready bool
		want  RunCounts
	}{
		{"an unfinished job of another workflow", job("build", 101, 1, ""), false, RunCounts{Passed: 1, Running: 1}},
		{"a failed job of another workflow", job("build", 101, 1, "failure"), true, RunCounts{Passed: 1, Failed: 1}},
		{"a failed job of its name", job("test", 101, 1, "failure"), true, RunCounts{Unresolved: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			later := job("test", 102, 2, "success")
			st := State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA, RunsWhole: true, Checks: map[string]Check{"test": later}}
			if tc.older.Name == later.Name {
				st.Runs = map[string][]Check{later.Name: {tc.older}}
			} else {
				st.Checks[tc.older.Name] = tc.older
			}
			if sum := SummaryOf(st); *sum.RunCounts != tc.want || SettlementReady(st) != tc.ready {
				t.Fatalf("beside a job of attempt 2 the report counts %+v, ready %t; want %+v, ready %t: no suite says that both are of one workflow", *sum.RunCounts, SettlementReady(st), tc.want, tc.ready)
			}
		})
	}
}
