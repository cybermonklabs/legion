package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type analyzedNode struct {
	NodeType         string         `json:"Node Type"`
	JoinType         string         `json:"Join Type,omitempty"`
	Relationship     string         `json:"Parent Relationship,omitempty"`
	SubplanName      string         `json:"Subplan Name,omitempty"`
	RelationName     string         `json:"Relation Name,omitempty"`
	Alias            string         `json:"Alias,omitempty"`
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

func (node analyzedNode) everyNode() []analyzedNode {
	nodes := []analyzedNode{node}
	for _, child := range node.Plans {
		nodes = append(nodes, child.everyNode()...)
	}
	return nodes
}

var joinTypes = []string{"Nested Loop", "Hash Join", "Merge Join"}

const inheritedValuesFunction = "dispatch_issue_inherited_values"

func analyzePlan(t *testing.T, database *store.Store, statement string, arguments ...any) (analyzedNode, string) {
	t.Helper()
	return analyzePlanOn(t, context.Background(), database.Pool, statement, arguments...)
}

func analyzePlanOn(t *testing.T, ctx context.Context, pool *store.Pool, statement string, arguments ...any) (analyzedNode, string) {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (analyze, format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return analyzedPlanOf(t, raw)
}

func analyzedPlanOf(t *testing.T, raw []byte) (analyzedNode, string) {
	t.Helper()
	var plans []struct {
		Plan analyzedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the explain answer (%v): %s", err, raw)
	}
	return plans[0].Plan, string(raw)
}

// If this test fails because it is brittle, delete it.
func TestABlockResolvesItsIssuesAlone(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	const limit = 5
	keys := fixture.keys[:limit]
	most := limit
	ctx := asRequest(fixture.server)
	if err := fixture.server.inReadSnapshot(ctx, func(tx pgx.Tx) error {
		run, batch := newIssueRun(keys), &pgx.Batch{}
		run.queue(batch)
		err := tx.SendBatch(ctx, batch).Close()
		for _, part := range run.parts {
			for _, facts := range part {
				most = max(most, len(facts.rows))
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read a run of %d issues: %v", limit, err)
	}
	for _, read := range []struct {
		name, statement string
		arguments       []any
		joins, rows     int
	}{
		{"a run", issueFactsQuery, []any{keys}, 6, most},
		{"a block", issueRowsQuery, []any{keys, false}, 1, limit},
	} {
		plan, text := analyzePlan(t, fixture.database, read.statement, read.arguments...)
		joins := 0
		for _, node := range plan.everyNode() {
			if node.NodeType == "Recursive Union" {
				t.Errorf("%s walks its issues' parents, whose values issue_resolved holds:\n%s", read.name, text)
			}
			if !slices.Contains(joinTypes, node.NodeType) || node.Loops == 0 {
				continue
			}
			joins++
			if node.Loops != 1 || node.Rows > float64(read.rows) {
				t.Errorf("%s of %d issues joins at %s with %.0f rows over %.0f loops, want at most %d rows over one loop:\n%s",
					read.name, limit, node.name(), node.Rows, node.Loops, read.rows, text)
			}
		}
		if joins < read.joins {
			t.Errorf("%s reads its values through %d joins, want at least %d:\n%s", read.name, joins, read.joins, text)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsEachResolvedTableOnce(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan, text := analyzePlan(t, fixture.database, issueFactsQuery, fixture.keys)
	for _, relation := range []string{"issue_resolved", "issue_links", "issue_components", "projects"} {
		read := 0
		for _, node := range plan.everyNode() {
			if node.RelationName != relation {
				continue
			}
			read++
			if node.Loops != 1 {
				t.Errorf("a run reads %s at %s over %.0f loops, want one:\n%s", relation, node.name(), node.Loops, text)
			}
		}
		if read != 1 {
			t.Errorf("a run reads %s at %d places of its plan, want one:\n%s", relation, read, text)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsOpenAsksThroughTheirIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan := planWithoutSeqScans(t, fixture.database, issueFactsQuery, fixture.keys)
	if explaintest.SeqScansRelation(t, plan, "asks") {
		t.Fatalf("a run scans asks sequentially; want a search of asks_open:\n%s", plan)
	}
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan, "asks_open", "a run", explaintest.CondOptional)
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsCancelledClosesThroughTheirIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan := planWithoutSeqScans(t, fixture.database, issueFactsQuery, fixture.keys)
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan, "events_cancelled_close", "a run", explaintest.CondOptional)
}

// If this test fails because it is brittle, delete it.
func TestTheListingReadsTheMoveOnlyWhenAskedAndOnlyForParkedRows(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	parked := []string{fixture.keys[4], fixture.keys[5]}
	for _, key := range parked {
		moveTestIssue(t, fixture.handler, key, "backlog", "alice")
	}
	generic := newForcedPlan(t, fixture.database, "force_generic_plan")
	for _, block := range []struct {
		name    string
		moved   bool
		generic bool
		loops   float64
	}{
		{"a block that does not ask for the move", false, false, 0},
		{"a block that asks for the move", true, false, float64(len(parked))},
		{"a generic block that does not ask for the move", false, true, 0},
		{"a generic block that asks for the move", true, true, float64(len(parked))},
	} {
		var plan analyzedNode
		var text string
		arguments := []any{fixture.keys, block.moved}
		if block.generic {
			reading := generic.explainPlanted(t, speedStatement{sql: issueRowsQuery, arguments: arguments})
			plan, text = reading.top, reading.plan
		} else {
			plan, text = analyzePlan(t, fixture.database, issueRowsQuery, arguments...)
		}
		reads, loops := 0, 0.0
		for _, node := range plan.everyNode() {
			if node.isBacklogMoveRead() {
				reads++
				loops += node.Loops
			}
		}
		if reads == 0 && (block.moved || block.generic) {
			t.Fatalf("%s holds no backlog-move read of events in its plan, so the plan cannot say whether the gate holds:\n%s", block.name, text)
		}
		if loops != block.loops {
			t.Errorf("%s reads move events over %.0f loops, want %.0f:\n%s", block.name, loops, block.loops, text)
		}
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

	bound, err := asof.Bind(listingTextsV1.atCut, cut)
	if err != nil {
		t.Fatalf("bind the listing to the cut %s: %v", cut, err)
	}
	const levels = 3
	plan, text := analyzePlan(t, database, bound,
		project, []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, true, false, false, "", "", cut.Time())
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
