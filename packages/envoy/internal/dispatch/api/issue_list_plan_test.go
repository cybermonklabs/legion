package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type analyzedNode struct {
	NodeType         string         `json:"Node Type"`
	Relationship     string         `json:"Parent Relationship,omitempty"`
	SubplanName      string         `json:"Subplan Name,omitempty"`
	RelationName     string         `json:"Relation Name,omitempty"`
	IndexName        string         `json:"Index Name,omitempty"`
	CTEName          string         `json:"CTE Name,omitempty"`
	FunctionName     string         `json:"Function Name,omitempty"`
	ScanDirection    string         `json:"Scan Direction,omitempty"`
	IndexCond        string         `json:"Index Cond,omitempty"`
	Filter           string         `json:"Filter,omitempty"`
	SortKey          []string       `json:"Sort Key,omitempty"`
	Rows             float64        `json:"Actual Rows"`
	Loops            float64        `json:"Actual Loops"`
	TotalTime        float64        `json:"Actual Total Time,omitempty"`
	HeapFetches      float64        `json:"Heap Fetches,omitempty"`
	RemovedByFilter  float64        `json:"Rows Removed by Filter,omitempty"`
	RemovedByJoin    float64        `json:"Rows Removed by Join Filter,omitempty"`
	RemovedByRecheck float64        `json:"Rows Removed by Index Recheck,omitempty"`
	SharedHitBlocks  float64        `json:"Shared Hit Blocks,omitempty"`
	SharedReadBlocks float64        `json:"Shared Read Blocks,omitempty"`
	TempReadBlocks   float64        `json:"Temp Read Blocks,omitempty"`
	TempWriteBlocks  float64        `json:"Temp Written Blocks,omitempty"`
	Plans            []analyzedNode `json:"Plans,omitempty"`
}

func (node analyzedNode) name() string {
	described := node.NodeType
	if node.RelationName != "" {
		described += " on " + node.RelationName
	}
	if node.IndexName != "" {
		described += " using " + node.IndexName
	}
	return described
}

func (node analyzedNode) attachSpine() []analyzedNode {
	spine := []analyzedNode{}
	for {
		if slices.Contains(joinTypes, node.NodeType) {
			spine = append(spine, node)
		}
		outer := -1
		for index, child := range node.Plans {
			if child.Relationship == "Outer" {
				outer = index
				break
			}
		}
		if outer < 0 {
			return spine
		}
		node = node.Plans[outer]
	}
}

func (node analyzedNode) everyNode() []analyzedNode {
	nodes := []analyzedNode{node}
	for _, child := range node.Plans {
		nodes = append(nodes, child.everyNode()...)
	}
	return nodes
}

const inheritanceFunction = "dispatch_issue_inheritance"

// parentWalk is one climb from a list's issues to their parents, with the read of the keys it starts from.
type parentWalk struct {
	term        string
	call, start analyzedNode
}

// parentWalks is every climb of the plan. The text of a limited reader climbs through a call of
// dispatch_issue_inheritance, since a parent can be hidden from that reader, and every other text
// climbs by a recursive union, which starts from its first input.
func (node analyzedNode) parentWalks(t *testing.T, limited bool) []parentWalk {
	t.Helper()
	if limited {
		return node.inheritanceWalks(t)
	}
	var walks []parentWalk
	for _, union := range node.everyNode() {
		if union.NodeType != "Recursive Union" {
			continue
		}
		if len(union.Plans) == 0 {
			t.Fatalf("the walk of %s has no base term", union.SubplanName)
		}
		walks = append(walks, parentWalk{term: strings.TrimPrefix(union.SubplanName, "CTE "), call: union, start: union.Plans[0]})
	}
	return walks
}

func (node analyzedNode) inheritanceWalks(t *testing.T) []parentWalk {
	t.Helper()
	var walks []parentWalk
	var visit func(node analyzedNode, term string, starts []analyzedNode)
	visit = func(node analyzedNode, term string, starts []analyzedNode) {
		if name, isTerm := strings.CutPrefix(node.SubplanName, "CTE "); isTerm {
			term, starts = name, nil
		}
		for _, child := range node.Plans {
			if child.Relationship == "InitPlan" && !strings.HasPrefix(child.SubplanName, "CTE ") {
				starts = append(slices.Clone(starts), child)
			}
		}
		if node.FunctionName == inheritanceFunction {
			if len(starts) != 1 {
				t.Fatalf("the walk of %s has %d reads that can give its keys, want one", term, len(starts))
			}
			walks = append(walks, parentWalk{term: term, call: node, start: starts[0]})
		}
		for _, child := range node.Plans {
			visit(child, term, starts)
		}
	}
	visit(node, "", nil)
	return walks
}

var joinTypes = []string{"Nested Loop", "Hash Join", "Merge Join"}

func analyzePlan(t *testing.T, database *store.Store, statement string, arguments ...any) (analyzedNode, string) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), "explain (analyze, format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the explain answer (%v): %s", err, raw)
	}
	return plans[0].Plan, string(raw)
}

// If this test fails because it is brittle, delete it.
func TestAPagedListingResolvesItsPageAlone(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	page := []any{"LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, false, false, "", "", 5, 10}
	pinned := []any{"LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, false, false, "", "", "alice", 2, 1}
	for _, listing := range []struct {
		name      string
		limited   bool
		statement string
		arguments []any
		limit     int
	}{
		{name: "the paged listing", statement: listingTextsV1.walk.paged, arguments: page, limit: 5},
		{name: "the paged pinned listing", statement: listingTextsV1.walk.pinnedPaged, arguments: pinned, limit: 2},
		{name: "a limited reader's paged listing", limited: true, statement: listingTextsV1Limited.walk.paged, arguments: page, limit: 5},
		{name: "a limited reader's paged pinned listing", limited: true, statement: listingTextsV1Limited.walk.pinnedPaged, arguments: pinned, limit: 2},
	} {
		t.Run(listing.name, func(t *testing.T) {
			plan, text := analyzePlan(t, fixture.database, listing.statement, listing.arguments...)
			name, limit := listing.name, listing.limit
			joins := plan.attachSpine()
			for _, node := range joins {
				if node.Loops != 1 || node.Rows > float64(limit) {
					t.Errorf("%s attaches rows at %s with %.0f rows over %.0f loops, want at most %d rows over one loop:\n%s",
						name, node.name(), node.Rows, node.Loops, limit, text)
				}
			}
			if len(joins) < 6 {
				t.Errorf("%s attaches its values through %d joins, want one for each of the six:\n%s", name, len(joins), text)
			}
			walks := plan.parentWalks(t, listing.limited)
			for _, walk := range walks {
				if walk.start.Rows > float64(limit) || walk.start.Loops > 1 || listing.limited && walk.call.Loops > 1 {
					t.Errorf("%s starts the walk of %s from %.0f keys over %.0f loops and runs it %.0f times, want at most the page's %d once:\n%s",
						name, walk.term, walk.start.Rows, walk.start.Loops, walk.call.Loops, limit, text)
				}
			}
			want, wantAre := speedPageWalks, speedPageWalksAre
			if listing.limited {
				want, wantAre = 3, "the walk up every page row's chain (subjects_chain), the advances filter's walk (advancing) and the priority filter's walk (priority_inherited)"
			}
			if len(walks) != want {
				t.Errorf("%s runs %d parent walks, want %d: %s:\n%s", name, len(walks), want, wantAre, text)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnpagedListingReadsEachResolvedTableOnce(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan, text := analyzePlan(t, fixture.database, listingTextsV1.walk.unpaged, "LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, false, false, "", "")
	for _, relation := range []string{"issue_links", "issue_components", "projects"} {
		read := 0
		for _, node := range plan.everyNode() {
			if node.RelationName != relation {
				continue
			}
			read++
			if node.Loops != 1 {
				t.Errorf("the listing reads %s at %s over %.0f loops, want one:\n%s", relation, node.name(), node.Loops, text)
			}
		}
		if read == 0 {
			t.Errorf("the listing reads no %s at all:\n%s", relation, text)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheListingReadsOpenAsksThroughTheirIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	firstKeys := explaintest.NewIndexKeys(fixture.database.Pool)
	for name, read := range map[string]struct {
		statement string
		arguments []any
	}{
		"the listing":       {listingTextsV1.walk.unpaged, []any{"LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, false, false, "", ""}},
		"the paged listing": {listingTextsV1.walk.paged, []any{"LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, false, false, "", "", 5, 10}},
	} {
		plan := planWithoutSeqScans(t, fixture.database, read.statement, read.arguments...)
		if explaintest.SeqScansRelation(t, plan, "asks") {
			t.Fatalf("%s scans asks sequentially; want a search of asks_open:\n%s", name, plan)
		}
		firstKeys.RequireIndexKeyed(t, plan, "asks_open", name, explaintest.CondOptional)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheListingReadsTheMoveOnlyWhenAskedAndOnlyForParkedRows(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	parked := []string{fixture.keys[4], fixture.keys[5]}
	for _, key := range parked {
		moveTestIssue(t, fixture.handler, key, "backlog", "alice")
	}
	for _, listing := range []struct {
		name    string
		moved   bool
		generic bool
		loops   float64
	}{
		{name: "a listing that does not ask for the move", moved: false, loops: 0},
		{name: "a listing that does not ask for the move, under the generic plan", moved: false, generic: true, loops: 0},
		{name: "a listing that asks for the move", moved: true, loops: float64(len(parked))},
		{name: "a listing that asks for the move, under the generic plan", moved: true, generic: true, loops: float64(len(parked))},
	} {
		var plan analyzedNode
		var text string
		if listing.generic {
			plan, text = analyzeGenericListingPlan(t, fixture.database, listingTextsV1.walk.unpaged, "{}", false, listing.moved)
		} else {
			plan, text = analyzePlan(t, fixture.database, listingTextsV1.walk.unpaged,
				"LIST", []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, false, listing.moved, false, "", "")
		}
		reads, loops := 0, 0.0
		for _, node := range plan.everyNode() {
			if node.RelationName == "events" {
				reads++
				loops += node.Loops
			}
		}
		if reads == 0 && (listing.moved || listing.generic) {
			t.Fatalf("%s holds no read of events in its plan, so the plan cannot say whether the gate holds:\n%s", listing.name, text)
		}
		if loops != listing.loops {
			t.Errorf("%s reads events over %.0f loops, want %.0f:\n%s", listing.name, loops, listing.loops, text)
		}
	}
}

func (node analyzedNode) scans(cte string) bool {
	return slices.ContainsFunc(node.everyNode(), func(below analyzedNode) bool { return below.CTEName == cte })
}

// If this test fails because it is brittle, delete it.
func TestThePriorityFilterClimbsOnceFromItsProjectsIssues(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	var candidates float64
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select count(*) from issues where project_key = 'LIST' and priority is null`).Scan(&candidates); err != nil {
		t.Fatalf("count LIST's issues with no priority of their own: %v", err)
	}
	type filteredListing struct {
		name    string
		levels  []int16
		literal string
		none    bool
		generic bool
		limited bool
	}
	listings := []filteredListing{
		{name: "a listing by priority 0", levels: []int16{0}, literal: "{0}"},
		{name: "a listing by priority 0, under the generic plan", levels: []int16{0}, literal: "{0}", generic: true},
		{name: "a listing by none", levels: []int16{}, literal: "{}", none: true},
		{name: "a listing by none, under the generic plan", levels: []int16{}, literal: "{}", none: true, generic: true},
		{name: "a listing that names no priority", levels: []int16{}, literal: "{}"},
		{name: "a listing that names no priority, under the generic plan", levels: []int16{}, literal: "{}", generic: true},
	}
	for _, listing := range slices.Clone(listings) {
		listing.name, listing.limited = listing.name+", in a limited reader's text", true
		listings = append(listings, listing)
	}
	for _, listing := range listings {
		t.Run(listing.name, func(t *testing.T) {
			statement, term := listingTextsV1.walk.unpaged, "priority_inherited_chain"
			if listing.limited {
				statement, term = listingTextsV1Limited.walk.unpaged, "priority_inherited"
			}
			var plan analyzedNode
			var text string
			if listing.generic {
				plan, text = analyzeGenericListingPlan(t, fixture.database, statement, listing.literal, listing.none, false)
			} else {
				plan, text = analyzePlan(t, fixture.database, statement,
					"LIST", []string{}, "", nil, []string{}, false, listing.levels, listing.none, nil, nil, []string{}, false, false, false, false, "", "")
			}
			name, filtered := listing.name, len(listing.levels) > 0 || listing.none
			walks := 0
			for _, walk := range plan.parentWalks(t, listing.limited) {
				if walk.term != term {
					continue
				}
				walks++
				switch {
				case !filtered && (walk.start.Loops != 0 || listing.limited && walk.call.Loops != 0):
					t.Errorf("%s reads the keys of the priority filter's walk over %.0f loops and runs it %.0f times, want never:\n%s",
						name, walk.start.Loops, walk.call.Loops, text)
				case filtered && (walk.call.Loops != 1 || walk.start.Loops != 1):
					t.Errorf("%s runs the priority filter's walk over %.0f loops from keys read over %.0f, want one each:\n%s",
						name, walk.call.Loops, walk.start.Loops, text)
				case filtered && (walk.start.Rows == 0 || walk.start.Rows > candidates):
					t.Errorf("%s starts the priority filter's walk from %.0f issues, want at least one and at most LIST's %.0f with no priority of their own:\n%s",
						name, walk.start.Rows, candidates, text)
				}
			}
			if walks != 1 {
				t.Fatalf("%s plans %d walks of the priority filter, want one:\n%s", name, walks, text)
			}
			if !filtered {
				return
			}
			tests := 0
			for _, node := range plan.everyNode() {
				if node.Relationship != "SubPlan" || !node.scans("priority_inherited") {
					continue
				}
				tests++
				if node.Loops > 1 {
					t.Errorf("%s tests the issues against the priority filter's answer at %s over %.0f loops, want one:\n%s",
						name, node.name(), node.Loops, text)
				}
			}
			if tests == 0 {
				t.Errorf("%s tests no issue against the priority filter's answer through a subplan:\n%s", name, text)
			}
		})
	}
}

func TestAnAdvancesListingAtACutStepsIntoChildrenOncePerLevel(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, priority = "ACWK", "asof-walk-levels"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A walk read at a cut"}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": priority, "title": "Advanced by a tree"}, "alice")
	root := asOfIssue(t, handler, map[string]any{"project": project, "title": "Root", "advances": []string{priority}})
	walked := 1
	for child := range 3 {
		middle := asOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Child %d", child), "parent": root.Key})
		walked++
		for leaf := range 20 {
			asOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Leaf %d.%d", child, leaf), "parent": middle.Key})
			walked++
		}
	}
	for other := range 30 {
		asOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Other %d", other)})
	}
	settle()
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	if _, err := database.Pool.Exec(context.Background(), "analyze"); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}

	bound, err := asof.Bind(listIssuesQueryAtCut, cut)
	if err != nil {
		t.Fatalf("bind the listing to the cut %s: %v", cut, err)
	}
	const levels = 3
	plan, text := analyzePlan(t, database, bound,
		project, []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, true, false, false, "", "")
	walks := 0
	for _, node := range plan.everyNode() {
		if node.SubplanName != "CTE advances_spread" {
			continue
		}
		walks++
		if node.NodeType != "Recursive Union" || len(node.Plans) != 2 {
			t.Fatalf("the listing at the cut plans advances_spread as %s with %d inputs, want a recursive union of two terms:\n%s",
				node.name(), len(node.Plans), text)
		}
		if node.Rows < float64(walked) {
			t.Fatalf("the walk at the cut holds %.0f rows, want at least the %d issues under the root that advances %s:\n%s",
				node.Rows, walked, priority, text)
		}
		for _, step := range node.Plans[1].everyNode() {
			if step.RelationName == "issues" && step.Loops > levels+1 {
				t.Errorf("the walk at the cut reads issues at %s over %.0f loops, want at most %d, one for each level of the walk and its last, empty one:\n%s",
					step.name(), step.Loops, levels+1, text)
			}
		}
	}
	if walks != 1 {
		t.Fatalf("the listing at the cut plans %d walks of advances_spread, want one:\n%s", walks, text)
	}
}

func analyzeGenericListingPlan(t *testing.T, database *store.Store, listing, levels string, none, moved bool) (analyzedNode, string) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	for _, statement := range []string{
		"set plan_cache_mode = force_generic_plan",
		"prepare generic_listing as " + listing,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("prepare the generic listing: %v", err)
		}
	}
	defer func() {
		if _, err := conn.Exec(ctx, "deallocate generic_listing"); err != nil {
			t.Errorf("deallocate the generic listing: %v", err)
		}
		if _, err := conn.Exec(ctx, "reset plan_cache_mode"); err != nil {
			t.Errorf("reset plan_cache_mode: %v", err)
		}
	}()
	var raw []byte
	if err := conn.QueryRow(ctx, fmt.Sprintf(
		"explain (analyze, format json) execute generic_listing('LIST', '{}', '', null, '{}', false, '%s', %t, null, null, '{}', false, false, %t, false, '', '')",
		levels, none, moved)).Scan(&raw); err != nil {
		t.Fatalf("explain the generic listing: %v", err)
	}
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the explain answer (%v): %s", err, raw)
	}
	return plans[0].Plan, string(raw)
}

// If this test fails because it is brittle, delete it.
func TestTheProjectListRunsNoSubqueryPerProject(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan, text := analyzePlan(t, fixture.database, projectListQuery)
	for _, node := range plan.everyNode() {
		if node.Relationship == "SubPlan" {
			t.Errorf("the project list runs %s as a subplan, want one grouped read for every project:\n%s", node.name(), text)
		}
		if node.RelationName == "asks" && node.Loops != 1 {
			t.Errorf("the project list reads asks at %s over %.0f loops, want one:\n%s", node.name(), node.Loops, text)
		}
	}
	if !strings.Contains(text, "asks") {
		t.Errorf("the project list's plan reads no asks at all:\n%s", text)
	}
}
