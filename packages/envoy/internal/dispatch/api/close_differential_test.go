package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closeDifferentialSeed     = 0x5eed8661
	closeDifferentialGraphs   = 128
	closeColdPreRunStatements = 1
	closePatchWindows         = 3
	closeStatusWindows        = 4
)

func closeDifferentialRun(t *testing.T) (seed uint64, count int) {
	t.Helper()
	seed, count = closeDifferentialSeed, closeDifferentialGraphs
	if text := os.Getenv("CLOSE_DIFFERENTIAL_SEED"); text != "" {
		parsed, err := strconv.ParseUint(text, 0, 64)
		if err != nil {
			t.Fatalf("CLOSE_DIFFERENTIAL_SEED=%q is no unsigned integer: %v", text, err)
		}
		seed = parsed
	}
	if text := os.Getenv("CLOSE_DIFFERENTIAL_GRAPHS"); text != "" {
		parsed, err := strconv.Atoi(text)
		if err != nil || parsed < 1 || parsed > 9999 {
			t.Fatalf("CLOSE_DIFFERENTIAL_GRAPHS=%q is no count from 1 to 9999: %v", text, err)
		}
		count = parsed
	}
	return seed, count
}

type diffStored struct {
	when     string
	decision storedDecision
}

func closeDifferentialDecisions(ctx context.Context, s *server, key string, cold bool) (map[string]string, []diffStored, error) {
	pool := s.deps.Store.Pool
	ctx = store.WithoutBeforeCommit(withCloseRequest(ctx))
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, false, nil, nil, resultsView{closeChecks: true})
	if reader != nil {
		if flushErr := reader.live().requestOf(ctx).flushWholeReads(ctx, pool); flushErr != nil {
			return nil, nil, flushErr
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if reader == nil {
		return nil, nil, errors.New("the live read decided no check")
	}
	live := make(map[string]string, len(results.Checks))
	for _, check := range results.Checks {
		live[check.BlockID] = check.PassStands.Answer
	}
	read := &closeCheckRead{copies: closeCopiesOf(reader)}
	if read.run, err = s.closeRunOf(ctx, reader); err != nil {
		return nil, nil, err
	}
	decide := func(when string) (diffStored, error) {
		snapshot, err := delivery.ReadCloseFacts(ctx, pool, key, read.run.queries(nil, read.copies))
		if err != nil {
			return diffStored{}, err
		}
		decision, err := s.decideFromStorage(ctx, pool, key, read, snapshot.Stored, read.run.keys)
		return diffStored{when: when, decision: decision}, err
	}
	var decisions []diffStored
	if cold {
		read.run.keys = closeKeySet{}
		first, err := decide("before the pre-run")
		if err != nil {
			return nil, nil, err
		}
		decisions = append(decisions, first)
	}
	if err := s.prepareCloseRun(ctx, pool, key, read); err != nil {
		return nil, nil, err
	}
	if flushErr := read.run.live.requestOf(ctx).flushWholeReads(ctx, pool); flushErr != nil {
		return nil, nil, flushErr
	}
	final, err := decide("after the pre-run")
	return live, append(decisions, final), err
}

type diffTally struct {
	compared, misses, landingsMissed bool
	live, stored                     map[string]string
	disagrees                        bool
}

func (tally diffTally) gives(answer string) bool {
	return slices.Contains(slices.Collect(maps.Values(tally.live)), answer)
}

// TestTheStoredDecisionAgreesWithTheLiveDecision generates storage graphs, one issue and one
// repository each, and compares the checks' answers of the live read a close makes, whose GitHub
// answers each repository's default branch and fails every other request, with the stored
// decision over the close's snapshot after the pre-run, with the same request's raw answers.
// Where the stored decision holds no miss, every check answers alike; where a miss remains, a
// check whose answers differ answers unknown on the stored side, never a yes or a no the live read
// did not give. It counts the answers of each kind, needs a yes in at least a quarter of the
// graphs and a no in some, and prints the share of graphs that end with a miss.
//
// CLOSE_DIFFERENTIAL_SEED and CLOSE_DIFFERENTIAL_GRAPHS replace the seed and the count of graphs.
//
// The generator leaves out cases that the close matrix covers:
//   - GitHub's listed check runs, which the GitHub here fails, so no head's listing depends on
//     another check's results (G-7 stored_run_passes, O2-a, J-5);
//   - a repository that only the stored view names, read by the fill (O2-d);
//   - the same repository, number and SHA with another open membership in the stored view than in
//     the live read, which needs a change between the two reads (J-1c same_head_merged_on_github);
//   - deploy checks (G-1, G-2).
//
// If this test fails because it is brittle, delete it.
func TestTheStoredDecisionAgreesWithTheLiveDecision(t *testing.T) {
	// Not parallel: its graphs fill every parallel slot, so a case beside it would count their time against its own case cap.
	compareEachGraph(t, false)
}

// TestTheStoredDecisionFromAColdStartAgreesWithTheLiveDecision is
// TestTheStoredDecisionAgreesWithTheLiveDecision with a stored run that starts from the issue's own
// facts and no key the live read traced, and a pre-run of one statement. It compares two stored
// decisions with the live read's: the one over the snapshot of the issue's own facts, before the
// pre-run asks any key, and the one after the pre-run, which reaches its landings, merges, branches
// and holds through the snapshot's own walk. Both hold misses in most graphs, and a fact the
// snapshot lacks, a landing set say, gives an unknown where the answers differ, never a yes or a
// no the live read did not give.
//
// If this test fails because it is brittle, delete it.
func TestTheStoredDecisionFromAColdStartAgreesWithTheLiveDecision(t *testing.T) {
	// Not parallel: its graphs fill every parallel slot, so a case beside it would count their time against its own case cap.
	compareEachGraph(t, true)
}

func compareEachGraph(t *testing.T, cold bool) {
	t.Helper()
	seed, count := closeDifferentialRun(t)
	graphs := make([]diffGraph, count)
	for index := range graphs {
		graphs[index] = newDiffGraph(seed, index, 0)
	}
	rig := newDiffRig(t, graphs)
	if cold {
		rig.served.closePreRunBound = closeColdPreRunStatements
	}
	tallies := make([]diffTally, count)
	t.Run("graphs", func(t *testing.T) {
		for index := range graphs {
			t.Run(fmt.Sprintf("%04d", index), func(t *testing.T) {
				t.Parallel()
				tallies[index] = rig.compare(t, graphs[index], count, cold)
			})
		}
	})
	liveKinds, storedKinds := map[string]int{}, map[string]int{}
	var compared, yes, no, missed, landingsMissed int
	var disagreeing []int
	for index, tally := range tallies {
		if !tally.compared {
			continue
		}
		compared++
		for _, answer := range tally.live {
			liveKinds[answer]++
		}
		for _, answer := range tally.stored {
			storedKinds[answer]++
		}
		if tally.gives(model.PassStandsYes) {
			yes++
		}
		if tally.gives(model.PassStandsNo) {
			no++
		}
		if tally.misses {
			missed++
		}
		if tally.landingsMissed {
			landingsMissed++
		}
		if tally.disagrees {
			disagreeing = append(disagreeing, index)
		}
	}
	t.Logf("seed %d, %d graphs, %d compared: live answers %v, stored answers %v; %d graphs give a yes, %d a no; %d graphs (%.1f%%) end with a miss, %d with a landing set missing; disagreeing graphs %v",
		seed, count, compared, liveKinds, storedKinds, yes, no, missed, 100*float64(missed)/float64(max(compared, 1)), landingsMissed, disagreeing)
	if yes*4 < count || no == 0 {
		t.Errorf("seed %d, %d graphs: %d give a yes and %d a no; the comparison needs a yes in at least a quarter of the graphs and a no in some",
			seed, count, yes, no)
	}
}

func (rig diffRig) compare(t *testing.T, g diffGraph, count int, cold bool) diffTally {
	t.Helper()
	built := rig.build(t, g)
	live, decisions, err := closeDifferentialDecisions(t.Context(), rig.served, built.issue, cold)
	if err != nil {
		t.Fatalf("seed %d, graph %d of %d: the close's decisions failed: %v\n%s", g.seed, g.index, count, err, g)
	}
	final := decisions[len(decisions)-1].decision
	tally := diffTally{compared: true, misses: final.misses.any(), landingsMissed: len(final.misses.keys.landings) > 0, live: live, stored: final.answers}
	var problems, decided []string
	for _, stored := range decisions {
		misses := stored.decision.misses.any()
		for _, check := range g.checks {
			liveAnswer, storedAnswer := live[check.id], stored.decision.answers[check.id]
			switch {
			case liveAnswer == storedAnswer:
			case !misses:
				problems = append(problems, fmt.Sprintf("%s, check %s answers %q live and %q stored, with no miss", stored.when, check.id, liveAnswer, storedAnswer))
			case storedAnswer != model.PassStandsUnknown:
				problems = append(problems, fmt.Sprintf("%s, check %s answers %q stored where the live read answers %q: a miss gave an answer that is not unknown",
					stored.when, check.id, storedAnswer, liveAnswer))
			}
		}
		decided = append(decided, fmt.Sprintf("stored %s %v, misses %+v", stored.when, stored.decision.answers, stored.decision.misses))
	}
	if len(problems) > 0 {
		tally.disagrees = true
		t.Errorf("seed %d, graph %d of %d (CLOSE_DIFFERENTIAL_SEED=%d CLOSE_DIFFERENTIAL_GRAPHS=%d): %s\nlive %v\n%s\n%s",
			g.seed, g.index, count, g.seed, count, strings.Join(problems, "; "), live, strings.Join(decided, "\n"), g)
	}
	return tally
}

var diffChanges = []string{"retract", "landing", "credit", "nothing"}

type diffSchedule struct {
	change string
	at     int
	group  bool
}

func newDiffSchedule(seed uint64, index int) diffSchedule {
	r := rand.New(rand.NewPCG(seed, uint64(index)|1<<40))
	return diffSchedule{change: diffPick(r, diffChanges), at: 1 + r.IntN(2), group: r.IntN(4) == 0}
}

type diffClosed struct {
	status   int
	code     string
	statuses []string
}

func (closed diffClosed) changed() bool {
	return closed.status == http.StatusServiceUnavailable && closed.code == "ISSUE_CHECKS_CHANGED"
}

// TestThePatchAndTheStatusChangeCloseEachGraphAlike closes each generated graph of
// TestTheStoredDecisionAgreesWithTheLiveDecision by the PATCH and by the status change, each on a
// copy of its own, with a schedule of changes: a pass retracted, a landing stored, a pull request
// credited to another issue, or nothing, stored before a chosen confirmation of the issue, and,
// for a quarter of the graphs, a child closed with the issue, which the PATCH closes first. Each
// path's first windows, one fewer than main needs on that path (3 for the PATCH, 4 for the status
// change), also change the inputs and change them back. Both paths give the same status and code
// and leave the issue in the same status (a refused group leaves the child closed on the PATCH and
// open on the status change, which reads every member before it writes one), and neither answers
// 503 ISSUE_CHECKS_CHANGED unless the close over the changed storage answers it too.
//
// If this test fails because it is brittle, delete it.
func TestThePatchAndTheStatusChangeCloseEachGraphAlike(t *testing.T) {
	// Not parallel: its graphs fill every parallel slot, so a case beside it would count their time against its own case cap.
	seed, count := closeDifferentialRun(t)
	graphs := make([]diffGraph, 0, 3*count)
	schedules := make([]diffSchedule, count)
	for index := range count {
		schedules[index] = newDiffSchedule(seed, index)
		for copy := 1; copy <= 3; copy++ {
			graphs = append(graphs, newDiffGraph(seed, index, copy))
		}
	}
	rig := newDiffRig(t, graphs)
	t.Run("graphs", func(t *testing.T) {
		for index := range count {
			t.Run(fmt.Sprintf("%04d", index), func(t *testing.T) {
				t.Parallel()
				rig.closeAlike(t, graphs[3*index:3*index+3], schedules[index], count)
			})
		}
	})
}

func (rig diffRig) closeAlike(t *testing.T, copies []diffGraph, schedule diffSchedule, count int) {
	t.Helper()
	patch := rig.closeBy(t, closeByPatch, copies[0], schedule, closePatchWindows-1)
	status := rig.closeBy(t, closeByStatusChange, copies[1], schedule, closeStatusWindows-1)
	g := copies[0]
	describe := func() string {
		return fmt.Sprintf("seed %d, graph %d of %d (CLOSE_DIFFERENTIAL_SEED=%d CLOSE_DIFFERENTIAL_GRAPHS=%d), schedule %+v",
			g.seed, g.index, count, g.seed, count, schedule)
	}
	if patch.status != status.status || patch.code != status.code || patch.statuses[len(patch.statuses)-1] != status.statuses[len(status.statuses)-1] {
		t.Errorf("%s: the PATCH answers %d %q and leaves %v; the status change answers %d %q and leaves %v\n%s",
			describe(), patch.status, patch.code, patch.statuses, status.status, status.code, status.statuses, g)
	}
	if !patch.changed() && !status.changed() {
		return
	}
	baseline := rig.closeBy(t, closeByPatch, copies[2], diffSchedule{change: schedule.change, group: schedule.group}, 0)
	if baseline.changed() {
		return
	}
	for _, closed := range []struct {
		path    closePath
		windows int
		answer  diffClosed
	}{{closeByPatch, closePatchWindows - 1, patch}, {closeByStatusChange, closeStatusWindows - 1, status}} {
		if closed.answer.changed() {
			t.Errorf("%s: the %s answers 503 ISSUE_CHECKS_CHANGED after %d changed windows, while the close of the changed storage answers %d %q\n%s",
				describe(), closed.path, closed.windows, baseline.status, baseline.code, g)
		}
	}
}

func (rig diffRig) closeBy(t *testing.T, path closePath, g diffGraph, schedule diffSchedule, windows int) diffClosed {
	t.Helper()
	built := rig.build(t, g)
	keys := []string{built.issue}
	if schedule.group {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fmt.Sprintf("DF%d%05d", g.copy, g.index), "title": "The issue's child", "parent": built.issue, "force": true,
		}, "alice")
		requireTaken(t, "create the issue's child", response, http.StatusCreated)
		keys = append([]string{decodeBody[testIssueWithSuggestions](t, response).Key}, keys...)
	}
	if windows == 0 {
		rig.change(t, g, built, schedule.change)
	} else {
		var mu sync.Mutex
		confirmed := 0
		rig.hooks.Store(built.issue, func(context.Context, string) func() {
			mu.Lock()
			confirmed++
			at := confirmed
			mu.Unlock()
			if at == schedule.at {
				rig.change(t, g, built, schedule.change)
			}
			if at > windows {
				return nil
			}
			rig.moveInputs(t, g, 1000)
			return func() { rig.moveInputs(t, g, -1000) }
		})
		defer rig.hooks.Delete(built.issue)
	}
	var answer *httptest.ResponseRecorder
	if path == closeByPatch {
		for _, key := range keys {
			answer = dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice")
			if answer.Code != http.StatusOK {
				break
			}
		}
	} else {
		answer = dispatchRequest(t, rig.handler, http.MethodPost, legionStatusChangePath(built.issue),
			map[string]any{"status": "done", "include_children": schedule.group}, "alice")
	}
	closed := diffClosed{status: answer.Code}
	if answer.Code != http.StatusOK {
		closed.code = decodeBody[refusalAnswer](t, answer).Code
	}
	for _, key := range keys {
		closed.statuses = append(closed.statuses, closeMatrixStatus(t, rig.database, key))
	}
	return closed
}

func (rig diffRig) moveInputs(t *testing.T, g diffGraph, by int) {
	t.Helper()
	seedExec(t, rig.database, "move the attribution rule of the issue's first merge", `
		update pull_request_heads set attribution_rule = attribution_rule + $3 where repo = $1 and number = $2
	`, g.repo, 10, by)
}

func (rig diffRig) change(t *testing.T, g diffGraph, built diffBuilt, change string) {
	t.Helper()
	first := g.pulls[0]
	switch change {
	case "retract":
		seedExec(t, rig.database, "another request retracts the issue's newest pass", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results
			where issue_key = $1 and verdict = 'pass' and id not in (select result_id from check_result_retractions)
			order by created_at desc, id desc
			limit 1
		`, built.issue)
	case "landing":
		head := first.merge
		if head == "" {
			head = first.head
		}
		seedExec(t, rig.database, "another request stores a landing of the issue's first merge", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, url, title,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, 900, $2, $3, $4, 'merged', $5, 'A landing', $6, $7, $8, now(), now())
			on conflict do nothing
		`, g.repo, head, first.baseRef, g.trunk, fmt.Sprintf("https://github.com/%s/pull/900", g.repo),
			fmt.Sprintf("%x%04x%035x", g.copy, g.index, 900), g.mergedAt(30), delivery.AttributionRuleVersion)
	case "credit":
		seedExec(t, rig.database, "another request credits the issue's first merge to another issue", `
			update pull_request_heads set issue_key = $3 where repo = $1 and number = $2
		`, g.repo, first.number, built.other)
	}
}
