package api

import (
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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/testwait"
)

var dependencyPropertySeeds = []uint64{17, 817, 7737}

const dependencyPropertyWorkers = 8
const dependencyPropertyRounds = 12

func TestConcurrentDependencyWritesKeepTheGraphsInvariants(t *testing.T) {
	// Not parallel: runDependencyProperty uses captureLogs to swap the default logger.
	seeds := dependencyPropertySeeds
	if raw := os.Getenv("DISPATCH_TEST_DEPENDENCY_SEED"); raw != "" {
		seed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatalf("DISPATCH_TEST_DEPENDENCY_SEED: %v", err)
		}
		seeds = []uint64{seed}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			if cycle := runDependencyProperty(t, seed, 0); len(cycle) != 0 {
				t.Fatalf("seed %d committed a wait cycle: %v", seed, cycle)
			}
		})
	}
}

func TestTheRigCatchesTheFaultThatStopsOrderingCaseA(t *testing.T) {
	// Not parallel: runDependencyProperty uses captureLogs to swap the default logger.
	t.Run("barrier_race", func(t *testing.T) {
		rig := newDependencyRaceRigOn(t, testServerOptions{dependencyFault: faultParentTreeShared})
		fixture := dependencyFixture{rig, 2, seedCrossingDependencyReparents}
		_, roles := fixture.seed(t)
		result := raceAtBarrier(t, rig, dependencyReparent("v1", "C", "P")(roles), dependencyReparent("v1", "M", "N")(roles))
		for index, answer := range result.answers {
			if !dependencyAnswerOf(t, answer).success() {
				t.Fatalf("faulted reparent %d answered %d %s; want both reparents to commit", index+1, answer.Code, answer.Body)
			}
		}
	})
	for _, seed := range dependencyPropertySeeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cycle := runDependencyProperty(t, seed, faultParentTreeShared)
			if len(cycle) == 0 {
				t.Fatalf("faulted run at seed %d committed no wait cycle", seed)
			}
			t.Logf("faulted run at seed %d committed a wait cycle: %v", seed, cycle)
		})
	}
}

type dependencyPropertyGenerator struct {
	random           *rand.Rand
	projects, issues []string
	reopenChildren   []string
	priorities       [2]string
	version          string
	subject, target  string
	title            string
}

type dependencyPropertyOperation struct {
	name  string
	kind  dependencyKind
	write func(dependencyPropertyGenerator) dependencyWriteRequest
}

var dependencyPropertyOperations = []dependencyPropertyOperation{
	{"blocked_by", dependencyBlockedBy, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		blockers := []string{g.target}
		if g.random.IntN(4) == 0 {
			blockers = []string{}
		}
		return g.patch(map[string]any{"blocked_by": blockers})
	}},
	{"reparent", dependencyReparentKind, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		var parent any = g.target
		if g.random.IntN(4) == 0 {
			parent = nil
		}
		return g.patch(map[string]any{"parent": parent})
	}},
	{"priority", dependencyPriority, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		priority := []any{nil, 2, 3}[g.random.IntN(3)]
		return g.patch(map[string]any{"priority": priority})
	}},
	{"acceptance", dependencyAcceptance, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.patch(propertyAcceptance("retro"))
	}},
	{"advances", dependencyAdvances, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		advances := []string{}
		if g.random.IntN(4) != 0 {
			advances = []string{g.priorities[g.random.IntN(len(g.priorities))]}
		}
		return g.patch(map[string]any{"advances": advances})
	}},
	{"repo", dependencyRepo, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		repo := []any{nil, "example/widget", "example/gadget"}[g.random.IntN(3)]
		return g.patch(map[string]any{"repo": repo})
	}},
	{"issue_components", dependencyComponents, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		var components any
		if g.random.IntN(2) == 0 {
			components = map[string]any{"mode": "none", "reason": "Process work"}
		}
		return g.patch(map[string]any{"components": components})
	}},
	{"create_under_parent_with_blocker", dependencyCreateUnderParentWithBlocker, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.create(map[string]any{"parent": g.subject, "blocked_by": []string{g.target}})
	}},
	{"create_under_parent", dependencyCreateUnderParent, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.create(map[string]any{"parent": g.subject})
	}},
	{"create_with_blocker_only", dependencyCreateWithBlockerOnly, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.create(map[string]any{"blocked_by": []string{g.target}})
	}},
	{"reopen", 0, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.patch(map[string]any{"status": "in_progress"})
	}},
	{"plain_status", 0, func(g dependencyPropertyGenerator) dependencyWriteRequest {
		return g.patch(map[string]any{"status": []string{"todo", "in_progress", "icebox"}[g.random.IntN(3)]})
	}},
}

func (g dependencyPropertyGenerator) patch(body map[string]any) dependencyWriteRequest {
	return dependencyPatch(g.version, g.subject, body)
}

func (g dependencyPropertyGenerator) create(body map[string]any) dependencyWriteRequest {
	body["title"], body["force"] = g.title, true
	return dependencyCreate(g.version, g.projects[g.random.IntN(len(g.projects))], "", body)
}

func propertyAcceptance(status string) map[string]any {
	return map[string]any{"status": status, "refuse_open_foreign_children": true}
}

func runDependencyProperty(t *testing.T, seed uint64, fault dependencyFault) []dependencyPropertyNode {
	t.Helper()
	t.Logf("dependency property seed %d", seed)
	// The server logs SQLSTATEs even when its HTTP response has no database error text.
	// The caller must not run in parallel: captureLogs swaps the default logger.
	logs := captureLogs(t)
	rig := newDependencyRaceRigOn(t, testServerOptions{dependencyFault: fault})
	installDependencyAcceptanceWitness(t, rig)
	g := dependencyPropertyGenerator{random: rand.New(rand.NewPCG(seed, 0)), projects: []string{"ALPHA", "BETA", "GAMMA", "DELTA"}}
	createTestProject(t, rig.handler, g.projects...)
	for i, title := range []string{"Keep the lights on", "Ship the daemon"} {
		g.priorities[i] = createTestPriority(t, rig.handler, map[string]any{"title": title}, "alice").ID
	}
	crossing := g.seed(t, rig)

	counts := map[dependencyAnswer]int{}
	check := func(operation string, write dependencyWriteRequest, response *httptest.ResponseRecorder) {
		t.Helper()
		answer := dependencyAnswerOf(t, response)
		counts[answer]++
		revisionRefused := operation == "advances" && answer == (dependencyAnswer{http.StatusConflict, "ADVANCES_REVISION"})
		if strings.Contains(response.Body.String(), "40P01") || !revisionRefused && !validDependencyPropertyAnswer(answer) {
			t.Errorf("seed %d %s %s %s %v: %d %s", seed, operation, write.method, write.route, write.body, response.Code, response.Body)
		}
	}
	order := g.random.Perm(len(dependencyPropertyOperations))
	firstReopen := true
	ctx := testwait.Context(t)
	for round := range dependencyPropertyRounds {
		var writes [dependencyPropertyWorkers]dependencyWriteRequest
		var operations [dependencyPropertyWorkers]string
		var requests [dependencyPropertyWorkers]*http.Request
		var responses [dependencyPropertyWorkers]*httptest.ResponseRecorder
		for worker := range dependencyPropertyWorkers {
			i := (round*dependencyPropertyWorkers + worker) % len(order)
			if i == 0 {
				g.random.Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
			}
			op := dependencyPropertyOperations[order[i]]
			g.version = []string{"v1", "v2"}[g.random.IntN(2)]
			subject := g.random.IntN(len(g.issues))
			target := (subject + 1 + g.random.IntN(len(g.issues)-1)) % len(g.issues)
			g.subject, g.target = g.issues[subject], g.issues[target]
			if op.name == "reopen" {
				g.subject = g.reopenChildren[g.random.IntN(len(g.reopenChildren))]
				if firstReopen {
					g.subject, firstReopen = g.reopenChildren[0], false
				}
			}
			g.title = fmt.Sprintf("Property write %d.%d", round, worker)
			writes[worker], operations[worker] = op.write(g), op.name
			write := writes[worker]
			requests[worker] = newDispatchRequest(t, write.method, write.route, write.body, "alice").WithContext(ctx)
		}
		start := make(chan struct{})
		var workers sync.WaitGroup
		for worker, request := range requests {
			workers.Go(func() {
				<-start
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				responses[worker] = response
			})
		}
		close(start)
		workers.Wait()
		for worker, response := range responses {
			check(operations[worker], writes[worker], response)
		}
	}
	// Reserve this generated component from the random writes. The barrier gives each seed
	// a crossing race that does not depend on the scheduler or get erased by a later unlink.
	if g.random.IntN(2) == 0 {
		crossing[0], crossing[1] = crossing[1], crossing[0]
	}
	race := raceAtBarrier(t, rig, crossing[0], crossing[1])
	for i, answer := range race.answers {
		check("crossing reparent", crossing[i], answer)
	}

	contended := dependencyAnswer{http.StatusServiceUnavailable, "DEPENDENCY_CONTENDED"}
	t.Logf("seed %d: %d answers 503 DEPENDENCY_CONTENDED", seed, counts[contended])
	delete(counts, contended)
	for answer, n := range counts {
		t.Logf("seed %d: %d answers %d %s", seed, n, answer.status, answer.code)
	}
	if lines := logs.Lines("40P01"); len(lines) != 0 {
		t.Errorf("seed %d logged SQLSTATE 40P01: %v", seed, lines)
	}
	checkDependencyAcceptanceWitness(t, rig)
	if fault == 0 {
		report, err := graphcensus.CensusPriorityMembers(ctx, rig.database)
		if err != nil {
			t.Fatalf("seed %d: census priority_members: %v", seed, err)
		}
		if !report.Equal() {
			var details strings.Builder
			report.Write(&details)
			t.Errorf("seed %d: priority_members disagrees with the walk:\n%s", seed, details.String())
		}
	}
	return dependencyPropertyCycle(t, rig)
}

func validDependencyPropertyAnswer(answer dependencyAnswer) bool {
	if answer.success() || answer == (dependencyAnswer{http.StatusServiceUnavailable, "DEPENDENCY_CONTENDED"}) ||
		answer == (dependencyAnswer{http.StatusServiceUnavailable, "WRITE_CONFLICT"}) {
		return true
	}
	if answer.status != http.StatusConflict {
		return false
	}
	switch answer.code {
	case "DEPENDENCY_CYCLE", "ISSUE_CYCLE", "PARENT_INPUT", "PARENT_TOO_DEEP", "FOREIGN_CHILD_OPEN", "PARENT_CONTENDED":
		return true
	}
	return false
}

func (g *dependencyPropertyGenerator) seed(t *testing.T, rig *dependencyRaceRig) [2]dependencyWriteRequest {
	t.Helper()
	// The first two issues are a foreign parent and a leaf child. The remaining issues
	// choose an earlier parent or start a new tree. Blockers point to earlier trees only,
	// so even a wait walk that traverses children cannot return to the tree it left.
	const randomIssues = 16
	var roots [randomIssues]int
	projects := g.random.Perm(len(g.projects))
	for i := range randomIssues {
		roots[i] = i
		var parent string
		switch {
		case i == 1:
			parent, roots[i] = g.issues[0], roots[0]
		case i > 2 && g.random.IntN(3) != 0:
			p := 2 + g.random.IntN(i-2) // Keep the first pair alone for its acceptance and reopen.
			parent, roots[i] = g.issues[p], roots[p]
		}
		project := g.projects[projects[i%len(projects)]]
		g.issues = append(g.issues, seedDependencyIssue(t, rig, project, fmt.Sprintf("forest issue %d", i), parent, nil))
	}
	for i, key := range g.issues {
		var candidates []string
		for j, target := range g.issues {
			if roots[j] < roots[i] {
				candidates = append(candidates, target)
			}
		}
		if len(candidates) > 0 && g.random.IntN(3) != 0 {
			seedDependencyPatch(t, rig, key, map[string]any{"blocked_by": []string{candidates[g.random.IntN(len(candidates))]}})
		}
	}
	seedDependencyPatch(t, rig, g.issues[1], propertyAcceptance("done"))
	seedDependencyPatch(t, rig, g.issues[0], propertyAcceptance("retro"))
	// Only the reopen operation writes this closed child, so it cannot produce an
	// unrelated ISSUE_CLOSED refusal. The first worker to reopen a child uses this one.
	g.reopenChildren = append(g.reopenChildren, g.issues[1])
	g.issues = slices.Delete(g.issues, 1, 2)

	roles := dependencyRoles{}
	names := []string{"C", "P", "M", "N"}
	g.random.Shuffle(len(names), func(a, b int) { names[a], names[b] = names[b], names[a] })
	for i, name := range names {
		project := g.projects[projects[i]]
		root := seedDependencyIssue(t, rig, project, name, "", nil)
		roles[name] = root
		g.reopenChildren = append(g.reopenChildren, seedDependencyIssue(t, rig, project, name+"'s child", root, nil))
	}
	seedDependencyPatch(t, rig, roles["C"], map[string]any{"blocked_by": []string{roles["N"]}})
	seedDependencyPatch(t, rig, roles["M"], map[string]any{"blocked_by": []string{roles["P"]}})
	return [2]dependencyWriteRequest{dependencyReparent("v1", "C", "P")(roles), dependencyReparent("v2", "M", "N")(roles)}
}

func installDependencyAcceptanceWitness(t *testing.T, rig *dependencyRaceRig) {
	t.Helper()
	// Only accepts enter retro or done in this generator. The first status event of an
	// acceptance sees children committed by that statement and records the count atomically
	// with the acceptance. Later reopens cannot change what this transaction witnessed.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create table dependency_acceptance_witness (
			transaction_id xid8 not null,
			issue_key text not null,
			open_foreign_children bigint not null,
			primary key (transaction_id, issue_key)
		);
		create function dependency_witness_acceptance() returns trigger language plpgsql as $$
		begin
			insert into dependency_acceptance_witness
			select pg_current_xact_id(), new.issue_key, count(child.key)
			from issues parent left join issues child on child.parent_key = parent.key
				and child.project_key <> parent.project_key and child.status not in ('done', 'icebox')
			where parent.key = new.issue_key
			on conflict do nothing;
			return new;
		end;
		$$;
		create trigger dependency_witness_acceptance before insert on events for each row
		when (new.type in ('issue.updated', 'issue.closed') and (new.payload -> 'changed') ? 'status'
			and new.payload ->> 'status' in ('retro', 'done'))
		execute function dependency_witness_acceptance();
	`); err != nil {
		t.Fatalf("install the acceptance witness: %v", err)
	}
}

func checkDependencyAcceptanceWitness(t *testing.T, rig *dependencyRaceRig) {
	t.Helper()
	var witnessed, events int
	var violations []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(array_agg(issue_key || ': ' || open_foreign_children) filter (where open_foreign_children <> 0), '{}')
		from dependency_acceptance_witness`).Scan(&witnessed, &violations); err != nil {
		t.Fatal(err)
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
		where type in ('issue.updated', 'issue.closed') and (payload -> 'changed') ? 'status'
		and payload ->> 'status' in ('retro', 'done')`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if witnessed < 2 || witnessed != events || len(violations) != 0 {
		t.Errorf("acceptance events=%d, witnesses=%d, issues with open foreign children=%v; want a zero count for every acceptance", events, witnessed, violations)
	}
}

type dependencyPropertyNode struct {
	key  string
	done bool
}

func (node dependencyPropertyNode) String() string {
	if node.done {
		return node.key + ".done"
	}
	return node.key + ".start"
}

func dependencyPropertyCycle(t *testing.T, rig *dependencyRaceRig) []dependencyPropertyNode {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select i.key, coalesce(i.parent_key, ''),
		array(select target_key from issue_links where issue_key = i.key and kind = 'blocked_by' order by target_key)
		from issues i`)
	if err != nil {
		t.Fatal(err)
	}
	parents := map[string]string{}
	edges := map[dependencyPropertyNode][]dependencyPropertyNode{}
	var key, parent string
	var blockers []string
	if _, err := pgx.ForEachRow(rows, []any{&key, &parent, &blockers}, func() error {
		parents[key] = parent
		start, done := dependencyPropertyNode{key, false}, dependencyPropertyNode{key, true}
		edges[done] = append(edges[done], start)
		if parent != "" {
			parentDone := dependencyPropertyNode{parent, true}
			edges[parentDone] = append(edges[parentDone], done)
			edges[start] = append(edges[start], dependencyPropertyNode{parent, false})
		}
		for _, blocker := range blockers {
			edges[start] = append(edges[start], dependencyPropertyNode{blocker, true})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	keys := slices.Sorted(maps.Keys(parents))
	for _, issue := range keys {
		current := issue
		for depth := 0; parents[current] != ""; depth++ {
			if depth == 32 {
				t.Errorf("%s has more than 32 parent links", issue)
				break
			}
			current = parents[current]
		}
	}
	// A node on the current DFS path closes a cycle. A finished node cannot do so.
	active := map[dependencyPropertyNode]int{}
	finished := map[dependencyPropertyNode]bool{}
	var path []dependencyPropertyNode
	var visit func(dependencyPropertyNode) []dependencyPropertyNode
	visit = func(node dependencyPropertyNode) []dependencyPropertyNode {
		if at, found := active[node]; found {
			return append(slices.Clone(path[at:]), node)
		}
		if finished[node] {
			return nil
		}
		active[node] = len(path)
		path = append(path, node)
		for _, next := range edges[node] {
			if cycle := visit(next); len(cycle) != 0 {
				return cycle
			}
		}
		path = path[:len(path)-1]
		delete(active, node)
		finished[node] = true
		return nil
	}
	for _, issue := range keys {
		if cycle := visit(dependencyPropertyNode{issue, true}); len(cycle) != 0 {
			return cycle
		}
	}
	return nil
}
