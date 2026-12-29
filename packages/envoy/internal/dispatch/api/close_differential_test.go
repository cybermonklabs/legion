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
	closeDifferentialGraphs   = 48
	closeDifferentialPaths    = 32
	closeColdPreRunStatements = 1
	closePatchWindows         = 3
	closeStatusWindows        = 4
)

func closeDifferentialRun(t *testing.T, graphs int) (seed uint64, count int) {
	t.Helper()
	seed, count = closeDifferentialSeed, graphs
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
	changed  bool
	decision storedDecision
}

func closeDifferentialLive(ctx context.Context, s *server, key string) (map[string]string, *comparisonReader, error) {
	results, reader, err := s.discoverIssueChecksView(ctx, key, noCommitNamed, false, nil, nil, resultsView{closeChecks: true})
	if reader != nil {
		if flushErr := reader.live().requestOf(ctx).flushWholeReads(ctx, s.deps.Store.Pool); flushErr != nil {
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
	return live, reader, nil
}

func closeDifferentialDecisions(ctx context.Context, s *server, key string, cold bool, between func(afterPreRun bool) bool) (map[string]string, []diffStored, error) {
	pool := s.deps.Store.Pool
	ctx = store.WithoutBeforeCommit(withCloseRequest(ctx))
	live, reader, err := closeDifferentialLive(ctx, s, key)
	if err != nil {
		return nil, nil, err
	}
	read := &closeCheckRead{copies: closeCopiesOf(reader)}
	if read.run, err = s.closeRunOf(ctx, reader); err != nil {
		return nil, nil, err
	}
	changed := between(false)
	decide := func(when string) (diffStored, error) {
		snapshot, err := delivery.ReadCloseFacts(ctx, pool, key, read.run.queries(nil, read.copies))
		if err != nil {
			return diffStored{}, err
		}
		decision, err := s.decideFromStorage(ctx, pool, key, read, snapshot.Stored, read.run.keys)
		return diffStored{when: when, changed: changed, decision: decision}, err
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
	changed = between(true) || changed
	final, err := decide("after the pre-run")
	return live, append(decisions, final), err
}

type diffTally struct {
	compared, misses, landingsMissed bool
	flipped, lateStored, staged      bool
	live, stored                     map[string]string
	disagrees                        bool
}

func (tally diffTally) gives(answer string) bool {
	return slices.Contains(slices.Collect(maps.Values(tally.live)), answer)
}

// TestTheStoredDecisionAgreesWithTheLiveDecision generates storage graphs, one issue and one
// repository each, and compares the checks' answers of the live read a close makes, whose GitHub
// answers each repository's default branch and the check runs it lists at each head and fails
// every other request, with the stored decision over the close's snapshot after the pre-run, with
// the same request's raw answers. Where the stored decision holds no miss, every check answers
// alike; where a miss remains, a check whose answers differ answers unknown on the stored side,
// never a yes or a no the live read did not give. It counts the answers of each kind, needs a yes
// in at least a quarter of the graphs and a no in some, and prints the share of graphs that end
// with a miss.
//
// Each graph is read on the listener's path (staged CI, with no event evidence served) with chance
// one in three, and on event evidence otherwise. On the listener's path each CI check names one of
// two jobs, GitHub lists jobs at each head that can differ from head to head, and the listener
// holds records beside them, some with the facts of a listed run's suite. Some graphs change
// between the live read and the stored view, all at once, before or after the pre-run, and the
// stored decisions are compared with a live read made after those changes: an open pull request of
// the issue is merged or credited to another issue; a pull request at one of the issue's merged
// heads, whose listener record alone holds the suite of that head's run as a workflow_dispatch run,
// is merged, credited to another issue, or credited to the issue from another; and a commit at which
// an own result and a linked repository's result lie turns on or off the branch of one of the two
// repositories. Where two of the issue's merges are followed into one integration branch, some
// graphs store a landing of that branch when the live read asks the landings of that branch a
// second time.
//
// It runs closeDifferentialGraphs graphs, few enough for a small test on CI's runner;
// CLOSE_DIFFERENTIAL_SEED and CLOSE_DIFFERENTIAL_GRAPHS replace the seed and the count of graphs,
// so a by-hand run can widen it.
//
// The generator leaves out cases that the close matrix covers:
//   - a repository that only the stored view names, read by the fill (O2-d);
//   - deploy checks (G-1, G-2).
//
// If this test fails because it is brittle, delete it.
func TestTheStoredDecisionAgreesWithTheLiveDecision(t *testing.T) {
	compareEachGraph(t, false)
}

// TestTheStoredDecisionFromAColdStartAgreesWithTheLiveDecision is
// TestTheStoredDecisionAgreesWithTheLiveDecision with a stored run that starts from the issue's own
// facts and no key the live read traced, and a pre-run of one statement. It compares two stored
// decisions with the live read's: the one over the snapshot of the issue's own facts, before the
// pre-run asks any key, and the one after the pre-run, which reaches its landings, merges, branches
// and holds through the snapshot's own walk. Both hold misses in most graphs, and a fact the
// snapshot lacks, a landing set say, gives an unknown where the answers differ, never a yes or a
// no the live read did not give. A graph whose integration branches are fewer than the walk's
// bound (mergeLandings) ends the pre-run with no landing set missing.
//
// If this test fails because it is brittle, delete it.
func TestTheStoredDecisionFromAColdStartAgreesWithTheLiveDecision(t *testing.T) {
	compareEachGraph(t, true)
}

func compareEachGraph(t *testing.T, cold bool) {
	t.Helper()
	seed, count := closeDifferentialRun(t, closeDifferentialGraphs)
	graphs := make([]diffGraph, count)
	for index := range graphs {
		graphs[index] = newDiffGraph(seed, index, 0)
	}
	rigs := newDiffRigs(t, graphs)
	if cold {
		for _, rig := range rigs {
			rig.served.closePreRunBound = closeColdPreRunStatements
		}
	}
	tallies := make([]diffTally, count)
	t.Run("graphs", func(t *testing.T) {
		for index := range graphs {
			t.Run(fmt.Sprintf("%04d", index), func(t *testing.T) {
				t.Parallel()
				tallies[index] = rigs[graphs[index].staged].compare(t, graphs[index], count, cold)
			})
		}
	})
	liveKinds, storedKinds := map[string]int{}, map[string]int{}
	var compared, yes, no, missed, staged, flipped, lateStored int
	var disagreeing, sharedHeads, turns []int
	var landingsMissed []string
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
			landingsMissed = append(landingsMissed, fmt.Sprintf("%d (%d hops)", index, graphs[index].hops))
		}
		if tally.staged {
			staged++
		}
		if tally.flipped {
			flipped++
		}
		if tally.lateStored {
			lateStored++
		}
		if g := graphs[index]; g.flip != nil && slices.ContainsFunc(g.records, func(record diffRecord) bool {
			return record.number == g.flip.number && record.event != ""
		}) {
			sharedHeads = append(sharedHeads, index)
		}
		if graphs[index].turn != nil {
			turns = append(turns, index)
		}
		if tally.disagrees {
			disagreeing = append(disagreeing, index)
		}
	}
	t.Logf("seed %d, %d graphs, %d compared (%d on the listener's path, %d changed between the views, %d with a landing stored between two queries, a pull request whose record alone holds its merged head's suite changing in %v, a commit of two repositories turning in %v): live answers %v, stored answers %v; %d graphs give a yes, %d a no; %d graphs (%.1f%%) end with a miss, %d with a landing set missing %v; disagreeing graphs %v",
		seed, count, compared, staged, flipped, lateStored, sharedHeads, turns, liveKinds, storedKinds, yes, no, missed, 100*float64(missed)/float64(max(compared, 1)), len(landingsMissed), landingsMissed, disagreeing)
	if yes*4 < count || no == 0 {
		t.Errorf("seed %d, %d graphs: %d give a yes and %d a no; the comparison needs a yes in at least a quarter of the graphs and a no in some",
			seed, count, yes, no)
	}
}

func (rig diffRig) compare(t *testing.T, g diffGraph, count int, cold bool) diffTally {
	t.Helper()
	built := rig.build(t, g)
	var late *diffLate
	if g.late != nil {
		late = rig.armLate(t, g)
		defer rig.disarmLate(g)
	}
	changed := false
	between := func(afterPreRun bool) bool {
		if !afterPreRun {
			rig.disarmLate(g)
		}
		moved := false
		if g.flip != nil && g.flip.afterPreRun == afterPreRun {
			rig.flipOpen(t, g, built)
			moved = true
		}
		if g.turn != nil && g.turn.afterPreRun == afterPreRun {
			rig.turnBranch(t, g)
			moved = true
		}
		changed = changed || moved
		return moved
	}
	live, decisions, err := closeDifferentialDecisions(t.Context(), rig.served, built.issue, cold, between)
	if err != nil {
		t.Fatalf("seed %d, graph %d of %d: the close's decisions failed: %v\n%s", g.seed, g.index, count, err, g)
	}
	after := live
	if changed {
		after, _, err = closeDifferentialLive(store.WithoutBeforeCommit(withCloseRequest(t.Context())), rig.served, built.issue)
		if err != nil {
			t.Fatalf("seed %d, graph %d of %d: the live read after the change between the views failed: %v\n%s", g.seed, g.index, count, err, g)
		}
	}
	final := decisions[len(decisions)-1].decision
	tally := diffTally{compared: true, misses: final.misses.any(), landingsMissed: len(final.misses.keys.landings) > 0,
		flipped: changed, lateStored: late != nil && late.stored.Load(), staged: g.staged, live: after, stored: final.answers}
	var problems, decided []string
	for _, stored := range decisions {
		reference, against := live, "the live read"
		if stored.changed {
			reference, against = after, "a live read after the change between the views"
		}
		misses := stored.decision.misses.any()
		for _, check := range g.checks {
			liveAnswer, storedAnswer := reference[check.id], stored.decision.answers[check.id]
			switch {
			case liveAnswer == storedAnswer:
			case !misses:
				problems = append(problems, fmt.Sprintf("%s, check %s answers %q in %s and %q stored, with no miss", stored.when, check.id, liveAnswer, against, storedAnswer))
			case storedAnswer != model.PassStandsUnknown:
				problems = append(problems, fmt.Sprintf("%s, check %s answers %q stored where %s answers %q: a miss gave an answer that is not unknown",
					stored.when, check.id, storedAnswer, against, liveAnswer))
			}
		}
		decided = append(decided, fmt.Sprintf("stored %s %v, misses %+v", stored.when, stored.decision.answers, stored.decision.misses))
	}
	if cold && tally.landingsMissed && g.hops < mergeLandings {
		problems = append(problems, fmt.Sprintf("after the pre-run of %d statement, the snapshot's walk left landing sets missing (%+v) of a graph with %d integration hops, within the walk's bound of %d",
			closeColdPreRunStatements, final.misses.keys.landings, g.hops, mergeLandings))
	}
	if len(problems) > 0 {
		tally.disagrees = true
		t.Errorf("seed %d, graph %d of %d (CLOSE_DIFFERENTIAL_SEED=%d CLOSE_DIFFERENTIAL_GRAPHS=%d): %s\nlive %v, a live read after the change between the views %v, a landing stored between two queries %t\n%s\n%s",
			g.seed, g.index, count, g.seed, count, strings.Join(problems, "; "), live, after, tally.lateStored, strings.Join(decided, "\n"), g)
	}
	return tally
}

var diffChanges = []string{"retract", "landing", "credit", "nothing"}

type diffSchedule struct {
	change string
	at     int
	group  bool
}

func newDiffSchedule(seed uint64, index int, g diffGraph) diffSchedule {
	r := rand.New(rand.NewPCG(seed, uint64(index)|1<<40))
	schedule := diffSchedule{change: diffPick(r, diffChanges), at: 1 + r.IntN(2), group: r.IntN(4) == 0}
	switch {
	case g.flip != nil && r.IntN(2) == 0:
		schedule.change = "open"
	case len(g.events)+len(g.records) > 0 && r.IntN(2) == 0:
		schedule.change = "ci"
	case g.turn != nil && r.IntN(2) == 0:
		schedule.change = "turn"
	}
	return schedule
}

type diffClosed struct {
	status   int
	code     string
	statuses []string
}

// TestThePatchAndTheStatusChangeCloseEachGraphAlike closes the first closeDifferentialPaths
// generated graphs of TestTheStoredDecisionAgreesWithTheLiveDecision by the PATCH and by the status
// change, each on a copy of its own, with a change drawn for each graph and stored before its first
// or second confirmation of the issue. The change is a pass retracted, a landing stored, a pull
// request credited to another issue, or nothing; with chance one in two it is instead, in a graph
// that changes a pull request between the views, that pull request merged or credited back to the
// issue, and failing that, in a graph that holds CI evidence, the CI evidence of each head that
// passed replaced by a failure, and failing that, in a graph whose commit turns on or off a branch
// between the views, that turn. With chance one in four a child is closed with the issue, which the
// PATCH closes first. Each path's first windows, one fewer than main needs on that path (3 for the
// PATCH, 4 for the status change), also change the inputs and change them back, so each path reads
// again after the change. Each path gives the status and code of a PATCH that closes a third copy
// whose storage changed before it, and leaves the issue in its status (a refused group leaves the
// child closed on the PATCH and open on the status change, which reads every member before it
// writes one). On the listener's path, no close request fetches the check runs of a head from
// GitHub twice.
//
// If this test fails because it is brittle, delete it.
func TestThePatchAndTheStatusChangeCloseEachGraphAlike(t *testing.T) {
	seed, count := closeDifferentialRun(t, closeDifferentialPaths)
	graphs := make([]diffGraph, 0, 3*count)
	schedules := make([]diffSchedule, count)
	for index := range count {
		for copy := 1; copy <= 3; copy++ {
			graphs = append(graphs, newDiffGraph(seed, index, copy))
		}
		schedules[index] = newDiffSchedule(seed, index, graphs[3*index])
	}
	rigs := newDiffRigs(t, graphs)
	t.Run("graphs", func(t *testing.T) {
		for index := range count {
			t.Run(fmt.Sprintf("%04d", index), func(t *testing.T) {
				t.Parallel()
				copies := graphs[3*index : 3*index+3]
				rigs[copies[0].staged].closeAlike(t, copies, schedules[index], count)
			})
		}
	})
}

func (rig diffRig) closeAlike(t *testing.T, copies []diffGraph, schedule diffSchedule, count int) {
	t.Helper()
	g := copies[0]
	describe := func() string {
		return fmt.Sprintf("seed %d, graph %d of %d (CLOSE_DIFFERENTIAL_SEED=%d CLOSE_DIFFERENTIAL_GRAPHS=%d), schedule %+v",
			g.seed, g.index, count, g.seed, count, schedule)
	}
	baseline := rig.closeBy(t, closeByPatch, copies[2], diffSchedule{change: schedule.change, group: schedule.group}, 0)
	for index, closed := range []struct {
		path    closePath
		windows int
	}{{closeByPatch, closePatchWindows - 1}, {closeByStatusChange, closeStatusWindows - 1}} {
		answer := rig.closeBy(t, closed.path, copies[index], schedule, closed.windows)
		if answer.status != baseline.status || answer.code != baseline.code || answer.statuses[len(answer.statuses)-1] != baseline.statuses[len(baseline.statuses)-1] {
			t.Errorf("%s: the %s answers %d %q and leaves %v after %d changed windows; the PATCH of the storage changed before it answers %d %q and leaves %v\n%s",
				describe(), closed.path, answer.status, answer.code, answer.statuses, closed.windows, baseline.status, baseline.code, baseline.statuses, copies[index])
		}
		for _, head := range slices.Sorted(maps.Keys(copies[index].listings)) {
			if got := rig.listed.of(head); got > 1 {
				t.Errorf("%s: the %s fetched the check runs of %s at %s %d times in one request, want at most once",
					describe(), closed.path, copies[index].repo, head, got)
			}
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
	case "open":
		if g.flip != nil {
			flip := *g.flip
			flip.moved = false
			g.flip = &flip
			rig.flipOpen(t, g, built)
		}
	case "ci":
		rig.failCI(g)
	case "turn":
		rig.turnBranch(t, g)
	}
}
