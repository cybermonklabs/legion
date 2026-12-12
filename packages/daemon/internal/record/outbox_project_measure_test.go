package record

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type outboxCapturedCase struct {
	name       string
	holder     bool
	statements []*pgplan.Statement
	policies   []outboxStatementPlan
	err        error
}

type outboxRelationCount struct {
	name  string
	count int64
}

type outboxPlanCapture struct {
	cases            []outboxCapturedCase
	version          string
	fixtureSource    string
	rows             int
	relations        []outboxRelationCount
	instrumentFailed bool
	// singleProject is a capture of a single-project production profile; growth is how many
	// times the profile's outbox it holds, and grown the same cases at ten times (clause 3).
	singleProject bool
	growth        int
	grown         *outboxPlanCapture
}

type outboxPlanCache struct {
	mu      sync.Mutex
	seen    uint64
	built   bool
	capture *outboxPlanCapture
}

// A repeated consumer begins a new go test run (-count or -cpu). Distinct consumers share one
// capture even when -parallel=1.
func (c *outboxPlanCache) load(consumer uint64, build func() *outboxPlanCapture) *outboxPlanCapture {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen&consumer != 0 {
		c.seen, c.built, c.capture = 0, false, nil
	}
	c.seen |= consumer
	if !c.built {
		c.built = true
		c.capture = build()
	}
	return c.capture
}

var sharedOutboxPlanCache outboxPlanCache

const (
	outboxIndexConsumer uint64 = 1 << iota
	outboxMeasureConsumer
	outboxHolderConsumer
)

func TestOutboxPlanCacheBuildsOnce(t *testing.T) {
	t.Parallel()
	var cache outboxPlanCache
	var builds atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			result := cache.load(uint64(1)<<i, func() *outboxPlanCapture {
				builds.Add(1)
				return &outboxPlanCapture{}
			})
			if result == nil {
				t.Error("the plan capture is missing")
			}
		})
	}
	wg.Wait()
	if got := builds.Load(); got != 1 {
		t.Fatalf("built %d plan captures, want one", got)
	}
}

func TestOutboxPlanCacheRebuildsForNextRun(t *testing.T) {
	t.Parallel()
	var cache outboxPlanCache
	var builds int
	build := func() *outboxPlanCapture {
		builds++
		return &outboxPlanCapture{}
	}
	cache.load(1, build)
	cache.load(2, build)
	cache.load(1, build)
	if builds != 2 {
		t.Fatalf("built %d plan captures over two runs, want two", builds)
	}
}

func TestOutboxPlanCacheKeepsFailedCaptureForAllConsumers(t *testing.T) {
	t.Parallel()
	var cache outboxPlanCache
	var builds int
	failed := func() *outboxPlanCapture {
		builds++
		return nil
	}
	if cache.load(outboxIndexConsumer, failed) != nil || cache.load(outboxMeasureConsumer, failed) != nil || builds != 1 {
		t.Fatalf("failed capture was rebuilt or replaced within one run: builds=%d", builds)
	}
	if cache.load(outboxIndexConsumer, func() *outboxPlanCapture {
		builds++
		return &outboxPlanCapture{}
	}) == nil || builds != 2 {
		t.Fatalf("next run did not rebuild the failed capture: builds=%d", builds)
	}
}

type outboxPlanChoice uint8

const (
	outboxProjectIndex outboxPlanChoice = iota
	outboxProjectOrIssueIndex
	outboxPrimaryIndex
)

type outboxStatementPlan struct {
	filter          string
	generic, custom outboxPlanChoice
	noBitmapGeneric bool
	laneListing     bool
	singleProject   bool
	noBitmapCustom  bool
}

type outboxPlanCase struct {
	name       string
	call       func(pgx.Tx) error
	statements []outboxStatementPlan
}

var holderClaimsPlan = outboxStatementPlan{
	filter: "o.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectIndex,
	noBitmapGeneric: true,
}

func requireOutboxStatement(t *testing.T, name string, statement *pgplan.Statement, policy outboxStatementPlan, rowLimit int64) {
	t.Helper()
	if policy.filter != "" && (!strings.Contains(statement.SQL, policy.filter) || strings.Contains(strings.ToLower(statement.SQL), "split_part")) {
		t.Errorf("%s: statement must filter on %s and contain no split_part", name, policy.filter)
	}
	forms := map[pgplan.Form]bool{}
	for _, measured := range statement.Measured {
		forms[measured.Form] = true
		t.Logf("call=%s form=%s plan=%s", name, measured.Form, measured.Plan)
		if policy.laneListing {
			requireLaneListingScope(t, name, measured, policy.singleProject)
			if policy.singleProject {
				continue
			}
		}
		choice, noBitmap := policy.generic, policy.noBitmapGeneric
		if measured.Form == pgplan.Custom {
			choice, noBitmap = policy.custom, policy.noBitmapCustom
		}
		// On a single-project fixture the project-index, no-bitmap and per-scan bound
		// clauses give way to clause 3 (reads stay flat when the project's outbox grows
		// tenfold); only the multi-project fixture keeps every clause as written
		// (verification v7, clause 3).
		if !policy.singleProject {
			single := *statement
			single.Measured = []pgplan.Measurement{measured}
			pgplan.Require(t, name, &single, "outbox", pgplan.Bound{Scans: []pgplan.Scan{
				{Index: "outbox_project_kind", Key: []string{"project"}, Rows: rowLimit},
				{Index: "outbox_project_kind_due", Key: []string{"project"}, Rows: rowLimit},
				{Index: "outbox_project_start", Key: []string{"project"}, Rows: rowLimit},
				{Index: "outbox_pause_due", Key: []string{"project"}, Rows: rowLimit},
				{Index: "outbox_issue", Key: []string{"issue"}, Rows: rowLimit},
				{Index: "outbox_state_seq_unique", Key: []string{"issue"}, Rows: rowLimit},
				{Index: "outbox_due", Range: "next_at", Rows: rowLimit},
				{Index: "outbox_pkey", Key: []string{"id"}, Rows: rowLimit},
			}})
			var scoped bool
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "outbox") {
				switch {
				case choice != outboxPrimaryIndex && (scan.Index == "outbox_project_kind" || scan.Index == "outbox_project_kind_due" || scan.Index == "outbox_project_start" || scan.Index == "outbox_pause_due") && strings.Contains(scan.IndexCond, "project"):
					scoped = true
				case choice == outboxProjectOrIssueIndex && (scan.Index == "outbox_issue" || (name == "DueRows/state" && scan.Index == "outbox_state_seq_unique")) && strings.Contains(scan.IndexCond, "issue"):
					scoped = true
				case choice == outboxPrimaryIndex && scan.Index == "outbox_pkey" && strings.Contains(scan.IndexCond, "id"):
					scoped = true
				}
			}
			if !scoped {
				t.Errorf("%s %s: no index permitted by its plan policy", name, measured.Form)
			}
			if noBitmap {
				for _, node := range pgplan.Nodes(t, measured.Plan) {
					if node.Relation == "outbox" && node.Type == "Bitmap Heap Scan" {
						t.Errorf("%s %s: outbox uses a bitmap heap scan", name, measured.Form)
					}
				}
			}
		}
	}
	if len(statement.Measured) != 2 || !forms[pgplan.Generic] || !forms[pgplan.Custom] {
		t.Errorf("%s: missing generic or custom plan: %v", name, forms)
	}
}

// The lane listing returns every row of its project. A single-project database can scan the
// table, but no outbox row may be filtered out. With several projects, its project-keyed index
// and a lossless scan keep rows of the other projects out.
func requireLaneListingScope(t *testing.T, name string, measured pgplan.Measurement, singleProject bool) {
	t.Helper()
	physical := 0
	for _, node := range pgplan.Nodes(t, measured.Plan) {
		if node.Relation != "outbox" || node.Type == "Bitmap Index Scan" {
			continue
		}
		if node.Type != "Seq Scan" && node.Type != "Index Scan" && node.Type != "Index Only Scan" && node.Type != "Bitmap Heap Scan" {
			continue
		}
		physical++
		if node.Type == "Seq Scan" && !singleProject {
			t.Errorf("%s %s: sequential scan can read another project", name, measured.Form)
		}
		if node.RowsRemovedByFilter != 0 || node.RowsRemovedByIndexRecheck != 0 || node.LossyBlocks != 0 {
			t.Errorf("%s %s: outbox scan filtered or rechecked rows: %+v", name, measured.Form, node)
		}
	}
	if physical != 1 {
		t.Errorf("%s %s: got %d outbox scans, want one", name, measured.Form, physical)
	}
}
func TestOutboxGrowthRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		baseRead, grownRead     int64
		baseAnswer, grownAnswer int64
		wantGrowth              bool
	}{
		{"decrease within limit", 20, 10, 0, 0, false},
		{"grown excess", 20, 100, 0, 0, true},
		{"returned rows account for growth", 60, 160, 50, 150, false},
		{"grown excess past limit", 60, 180, 50, 150, true},
		{"both at limit", 128, 1028, 100, 1000, false},
		{"base excess past limit", 129, 1002, 100, 1000, true},
	} {
		_, _, _, got := outboxGrowthRule(tc.baseRead, tc.grownRead, tc.baseAnswer, tc.grownAnswer)
		if got != tc.wantGrowth {
			t.Errorf("%s reads %d->%d, answers %d->%d: growth=%t, want %t",
				tc.name, tc.baseRead, tc.grownRead, tc.baseAnswer, tc.grownAnswer, got, tc.wantGrowth)
		}
	}
}

func TestHolderGrowthCountsOnlyOutboxAnswers(t *testing.T) {
	t.Parallel()
	plan := json.RawMessage(`{"Node Type":"Append","Actual Rows":574,"Actual Loops":1,"Plans":[{"Node Type":"Aggregate","Subplan Name":"CTE starts","Actual Rows":2,"Actual Loops":1}]}`)
	if got := returnedRows(t, plan); got != 574 {
		t.Fatalf("statement returned %d rows, want 574", got)
	}
	for _, name := range []string{"HolderClaims", "HolderClaimsOfIssue"} {
		if got := returnedOutboxRows(t, name, plan); got != 2 {
			t.Errorf("%s returned %d outbox-derived rows, want 2", name, got)
		}
	}
}

func TestNoticeExistsCountsOutboxRowsNotBooleanAnswer(t *testing.T) {
	t.Parallel()
	plan := json.RawMessage(`{"Node Type":"Result","Actual Rows":1,"Actual Loops":1,"Plans":[{"Node Type":"Index Scan","Subplan Name":"InitPlan 1","Relation Name":"outbox","Actual Rows":0,"Actual Loops":1}]}`)
	if got := returnedRows(t, plan); got != 1 {
		t.Fatalf("statement returned %d rows, want one boolean row", got)
	}
	if got := returnedOutboxRows(t, "ControllerNoticePending", plan); got != 0 {
		t.Fatalf("outbox returned %d rows, want none", got)
	}
}

func outboxGrowthRule(baseRead, grownRead, baseAnswer, grownAnswer int64) (string, int64, int64, bool) {
	rule := "outbox rows read beyond rows returned"
	baseRead, grownRead = baseRead-baseAnswer, grownRead-grownAnswer
	return rule, baseRead, grownRead, baseRead > pgplan.OutboxExcessRowsLimit || grownRead > pgplan.OutboxExcessRowsLimit
}

// requireFlatGrowth compares outbox reads beyond outbox-derived answers; for HolderClaims those
// are the starts CTE's rows, not the unrelated claims returned by the statement. The lane listing
// has its own scope check.
func requireFlatGrowth(t *testing.T, name string, i int, base, grown *pgplan.Statement, policy outboxStatementPlan, baseRows, grownRows int) {
	t.Helper()
	if policy.laneListing {
		return
	}
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		b, okB := measuredForm(base, form)
		g, okG := measuredForm(grown, form)
		if !okB || !okG {
			t.Errorf("%s statement=%d %s: no measurement at one size (base %t, grown %t)", name, i+1, form, okB, okG)
			continue
		}
		bAnswer, gAnswer := returnedRows(t, b.Plan), returnedRows(t, g.Plan)
		bRet, gRet := returnedOutboxRows(t, name, b.Plan), returnedOutboxRows(t, name, g.Plan)
		if bRet > b.RowsRead || gRet > g.RowsRead || bRet < 0 || gRet < 0 {
			t.Errorf("%s statement=%d %s: outbox answers %d->%d exceed reads %d->%d", name, i+1, form, bRet, gRet, b.RowsRead, g.RowsRead)
			continue
		}
		bBlocks, gBlocks := pgplan.SharedBlocks(t, b.Plan), pgplan.SharedBlocks(t, g.Plan)
		rule, bRead, gRead, grew := outboxGrowthRule(b.RowsRead, g.RowsRead, bRet, gRet)
		t.Logf("growth call=%s statement=%d form=%s outbox=%d->%d rule=%q rows_read=%d->%d outbox_returned=%d->%d statement_returned=%d->%d blocks_hit+read=%d->%d",
			name, i+1, form, baseRows, grownRows, rule, b.RowsRead, g.RowsRead, bRet, gRet, bAnswer, gAnswer, bBlocks.Hit+bBlocks.Read, gBlocks.Hit+gBlocks.Read)
		limit, err := pgplan.OutboxBlockGrowthLimit(bBlocks.Hit+bBlocks.Read, bRet, gRet)
		if err != nil {
			t.Errorf("%s statement=%d %s: invalid block evidence: %v", name, i+1, form, err)
			continue
		}
		grownBlocks := gBlocks.Hit + gBlocks.Read
		if grownBlocks < 0 {
			t.Errorf("%s statement=%d %s: negative grown block count %d", name, i+1, form, grownBlocks)
		} else if float64(grownBlocks) > limit {
			t.Errorf("%s statement=%d %s: whole-plan shared blocks grew to %d, above limit %.2f", name, i+1, form, grownBlocks, limit)
		}
		if grew {
			t.Errorf("%s statement=%d %s: %s was %d->%d, above the limit %d",
				name, i+1, form, rule, bRead, gRead, pgplan.OutboxExcessRowsLimit)
		}
	}
}

// measuredForm is statement's measurement in form.
func measuredForm(statement *pgplan.Statement, form pgplan.Form) (pgplan.Measurement, bool) {
	for _, measured := range statement.Measured {
		if measured.Form == form {
			return measured, true
		}
	}
	return pgplan.Measurement{}, false
}

// returnedRows is the rows an analyzed plan's root returned, over its loops.
func returnedRows(t *testing.T, plan json.RawMessage) int64 {
	t.Helper()
	nodes := pgplan.Nodes(t, plan)
	if len(nodes) == 0 || nodes[0].Type == "" {
		t.Fatal("measured plan has no root")
	}
	return int64(nodes[0].Rows * nodes[0].Loops)
}

func returnedOutboxRows(t *testing.T, name string, plan json.RawMessage) int64 {
	t.Helper()
	subplan := ""
	switch name {
	case "HolderClaims", "HolderClaimsOfIssue":
		subplan = "CTE starts"
	case "ControllerNoticePending":
		subplan = "InitPlan 1"
	default:
		return returnedRows(t, plan)
	}
	for _, node := range pgplan.Nodes(t, plan) {
		if node.SubplanName == subplan {
			return int64(node.Rows * node.Loops)
		}
	}
	t.Fatalf("%s plan has no %s; outbox-derived answers cannot be measured", name, subplan)
	return 0
}

// TestMeasureProjectOutboxStatements records the SQL actually sent by each record call. The
// fixture's cardinality can be raised to the production outbox count for the build-Job run.
func TestMeasureProjectOutboxStatements(t *testing.T) {
	t.Parallel()
	measureProjectOutboxStatements(t, outboxMeasureConsumer, false)
}

func measureProjectOutboxStatements(t *testing.T, consumer uint64, holderOnly bool) {
	t.Helper()
	capture := sharedOutboxPlanCache.load(consumer, func() *outboxPlanCapture { return captureProjectOutboxStatements(t) })
	if capture == nil {
		t.Fatal("the shared outbox plan capture failed")
	}
	if len(capture.cases) != 17 {
		t.Fatalf("captured %d outbox cases, want 17", len(capture.cases))
	}
	if capture.singleProject && (capture.grown == nil || len(capture.grown.cases) != len(capture.cases)) {
		t.Fatal("a single-project capture needs its tenfold capture of every case: clause 3 is unmeasured without it")
	}
	if capture.instrumentFailed {
		t.Error("the shared outbox plan capture reported an instrumentation failure")
	}
	t.Logf("PostgreSQL: %s; fixture source: %s; generated outbox rows=%d", capture.version, capture.fixtureSource, capture.rows-3)
	for _, relation := range capture.relations {
		t.Logf("relation=%s count=%d source=fixture", relation.name, relation.count)
	}
	selected := 0
	for ci, tc := range capture.cases {
		if holderOnly && !tc.holder {
			continue
		}
		selected++
		t.Run(tc.name, func(t *testing.T) {
			if tc.err != nil {
				t.Fatal(tc.err)
			}
			if len(tc.statements) != len(tc.policies) {
				t.Fatalf("captured %d outbox statements, want %d", len(tc.statements), len(tc.policies))
			}
			for i, statement := range tc.statements {
				t.Logf("call=%s statement=%d writes=%t SQL:\n%s\nparameters=%#v", tc.name, i+1, statement.Writes, statement.SQL, statement.Args)
				requireOutboxStatement(t, tc.name, statement, tc.policies[i], int64(capture.rows))
			}
			if capture.grown == nil {
				return
			}
			grown := capture.grown.cases[ci]
			if grown.err != nil {
				t.Fatalf("%dx: %v", capture.grown.growth, grown.err)
			}
			if grown.name != tc.name || len(grown.statements) != len(tc.statements) {
				t.Fatalf("%dx capture of %s holds %d statements of %s, want %d", capture.grown.growth, tc.name, len(grown.statements), grown.name, len(tc.statements))
			}
			for i, statement := range grown.statements {
				requireOutboxStatement(t, fmt.Sprintf("%s (%dx)", tc.name, capture.grown.growth), statement, tc.policies[i], int64(capture.grown.rows))
				requireFlatGrowth(t, tc.name, i, tc.statements[i], statement, tc.policies[i], capture.rows, capture.grown.rows)
			}
		})
	}
	if holderOnly && selected != 1 {
		t.Errorf("selected %d holder cases, want one", selected)
	}
	t.Logf("fixture total outbox rows: %d", capture.rows)
}

// captureProjectOutboxStatements captures every case on the shared fixture. On a single-project
// production profile it captures them again with the project's outbox ten times as large
// (outboxPlanCapture.grown), for clause 3 of c-outbox-index-plan.
func captureProjectOutboxStatements(t *testing.T) *outboxPlanCapture {
	t.Helper()
	capture := captureProjectOutboxStatementsAt(t, 1)
	if capture != nil && capture.singleProject {
		capture.grown = captureProjectOutboxStatementsAt(t, 10)
		if capture.grown == nil || capture.grown.instrumentFailed {
			capture.instrumentFailed = true
		}
	}
	return capture
}

// captureProjectOutboxStatementsAt builds the fixture with growth times the profile's outbox rows
// (the same generator over the same issues, so each issue's rows grow) and captures every case.
func captureProjectOutboxStatementsAt(t *testing.T, growth int) *outboxPlanCapture {
	t.Helper()
	t.Logf("building the shared outbox fixture at %dx", growth)
	ctx := context.Background()
	profile := readOutboxProductionProfile(t)
	fixtureSource := "generate_series plus one notice, two held starts, one pause, two issues and two slots"
	if profile != nil {
		fixtureSource = "single-project " + profile.Shape + " production-count profile"
		if growth > 1 {
			fixtureSource += fmt.Sprintf(", outbox grown %dx over the same issues", growth)
		}
	}
	n := 50000
	projectKey, otherProject := "LEGION", "OTHR"
	if profile != nil {
		projectKey = strings.ToUpper(profile.Shape)
		otherProject = projectKey
		n = profile.selected().Outbox*growth - 3
	} else if value := os.Getenv("LEGION_OUTBOX_PLAN_ROWS"); value != "" {
		var err error
		n, err = strconv.Atoi(value)
		if err != nil || n < 50000 {
			t.Fatalf("LEGION_OUTBOX_PLAN_ROWS must be an integer >= 50000: %q", value)
		}
	}
	issue, otherIssue := projectKey+"-100", otherProject+"-100"
	if profile != nil {
		otherIssue = projectKey + "-101"
	}
	template := testpg.Clone(t, "outbox_measure_template")
	seed, err := pgxpool.New(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	seedProject, issueCycle := "", 1
	if profile != nil {
		seedProject, issueCycle = projectKey, profile.selected().Issues-2
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select case when $2::text <> '' and i = 1 then '`+string(OutboxKindGateSeed)+`'
		            when $2::text <> '' and i = 2 then '`+string(OutboxKindPendingBasisSeed)+`'
		            when i = 3 then '`+string(OutboxKindStateChange)+`'
		            when (i / 100) % 10 = 0 then 'notice' else 'dispatch_message' end,
		case when i = 3 then coalesce(nullif($2::text, ''), 'LEGION')
		     when $2::text <> '' then $2 || '-' || (100001 + (i - 1) % $3::int)
		     else (case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100)::text end) || '-' || i end,
		'{}'::jsonb, 0, case when i = 3 then now() - interval '1 hour' when (i / 100) % 10 = 0 then now() + interval '1 hour' else now() - interval '1 hour' end,
		'' from generate_series(1, $1::int) i`, n, seedProject, issueCycle)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	row, err := NewOutboxRow(projectKey, ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{ID: 1, Consumer: "fixture", Subject: "fixture"}}}, time.Now().UTC())
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1,$2,$3,0,$4,'')`, string(row.Kind), row.Issue, string(row.Payload), row.NextAt)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var pauseID int64
	if err := seed.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, now() - interval '1 hour', 'operator', 'fixture') returning id`, projectKey).Scan(&pauseID); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"start","role":"implementer","needsSlot":true}'::jsonb, 0, now() - interval '1 hour', ''),
		       ('supervise', $2, '{"op":"start","role":"architect"}'::jsonb, 0, now() - interval '1 hour', '')`, issue, otherIssue)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	_, err = seed.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, $3, 'fixture', 'implementing', 1, 'in_progress', '000100', 0),
		       ($2, $2, $4, 'fixture', 'implementing', 1, 'in_progress', '000100', 0)`, issue, otherIssue, projectKey, otherProject)
	if err != nil {
		seed.Close()
		t.Fatal(err)
	}
	if _, err := seed.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 1, now()), ($2, 2, now())`, issue, otherIssue); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	if profile != nil {
		if err := profile.seed(ctx, seed, projectKey, n+3, growth); err != nil {
			seed.Close()
			t.Fatal(err)
		}
	}
	if _, err := seed.Exec(ctx, `analyze outbox; analyze slots; analyze issues; analyze claims; analyze project_pauses;
		analyze pod_resumes; analyze pending_task_deliveries; analyze issue_releases`); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	var version string
	if err := seed.QueryRow(ctx, `select version()`).Scan(&version); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	capture := &outboxPlanCapture{version: version, fixtureSource: fixtureSource, rows: n + 3, singleProject: profile != nil, growth: growth}
	for _, relation := range []string{"outbox", "issues", "slots", "claims", "project_pauses", "pod_resumes", "pending_task_deliveries", "issue_releases"} {
		var count int64
		if err := seed.QueryRow(ctx, "select count(*) from "+pgx.Identifier{relation}.Sanitize()).Scan(&count); err != nil {
			seed.Close()
			t.Fatal(err)
		}
		if relation == "outbox" && count != int64(capture.rows) {
			seed.Close()
			t.Fatalf("fixture holds %d outbox rows, want %d", count, capture.rows)
		}
		capture.relations = append(capture.relations, outboxRelationCount{name: relation, count: count})
	}
	expectedHolders := 1
	if profile != nil {
		var outside, heldClaims int
		err := seed.QueryRow(ctx, `select
			(select count(*) from outbox where split_part(issue, '-', 1) <> $1) +
			(select count(*) from issues where project <> $1) +
			(select count(*) from claims where project <> lower($1)) +
			(select count(*) from pod_resumes where project <> lower($1)) +
			(select count(*) from project_pauses where project <> $1) +
			(select count(*) from issue_releases where project <> lower($1))`, projectKey).Scan(&outside)
		if err != nil || outside != 0 {
			seed.Close()
			t.Fatalf("fixture has %d rows outside %s: %v", outside, projectKey, err)
		}
		if err := seed.QueryRow(ctx, `select count(*) from claims where project = lower($1)
			and issue in (select issue from slots)`, projectKey).Scan(&heldClaims); err != nil {
			seed.Close()
			t.Fatal(err)
		}
		// The two seeded starts have no matching claim; each adds one start-only result.
		expectedHolders = heldClaims + 2
		t.Logf("fixture project=%s outbox=%d outside_project=%d slotted_claims=%d expected_holders=%d",
			projectKey, capture.rows, outside, heldClaims, expectedHolders)
	}
	seed.Close()
	fixtureDSN := pgplan.Copy(t, template)
	openWrite := pgplan.WritesOn(func(tb testing.TB) *pgxpool.Pool {
		config, err := store.PoolConfig(pgplan.Copy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	})
	s := NewStore()
	now := time.Now().UTC()
	sp := profile != nil
	project := outboxStatementPlan{filter: "project = $", generic: outboxProjectIndex, custom: outboxProjectIndex, singleProject: sp}
	dueProject := outboxStatementPlan{filter: "outbox.project = $", generic: outboxProjectIndex, custom: outboxProjectIndex, singleProject: sp}
	unfinished := project
	unfinished.laneListing = true
	dueIssue := outboxStatementPlan{filter: "outbox.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectOrIssueIndex, noBitmapGeneric: true, noBitmapCustom: true, singleProject: sp}
	holderIssue := outboxStatementPlan{filter: "o.project = $", generic: outboxProjectOrIssueIndex, custom: outboxProjectIndex, noBitmapGeneric: true, singleProject: sp}
	primary := outboxStatementPlan{generic: outboxPrimaryIndex, custom: outboxPrimaryIndex}
	holderPlan := holderClaimsPlan
	holderPlan.singleProject = sp
	holder := outboxPlanCase{"HolderClaims", func(tx pgx.Tx) error {
		claims, err := s.HolderClaims(ctx, tx, strings.ToLower(projectKey), projectKey)
		if err == nil && (len(claims) != expectedHolders || !slices.ContainsFunc(claims, func(c HolderClaim) bool { return c.Issue == issue })) {
			return fmt.Errorf("holder claims count=%d includes %s=%t, want %d and true", len(claims), issue,
				slices.ContainsFunc(claims, func(c HolderClaim) bool { return c.Issue == issue }), expectedHolders)
		}
		return err
	}, []outboxStatementPlan{holderPlan}}
	cases := []outboxPlanCase{
		holder,
		{"HolderClaimsOfIssue", func(tx pgx.Tx) error {
			_, e := s.HolderClaimsOfIssue(ctx, tx, strings.ToLower(projectKey), projectKey, issue)
			return e
		}, []outboxStatementPlan{holderIssue}},
		{"DueRows/project", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, projectKey, "", nil, now); return e }, []outboxStatementPlan{dueProject}},
		{"DueRows/issue", func(tx pgx.Tx) error { _, e := s.DueRows(ctx, tx, projectKey, issue, nil, now); return e }, []outboxStatementPlan{dueIssue}},
		{"DueRows/state", func(tx pgx.Tx) error {
			rows, e := s.DueRows(ctx, tx, projectKey, projectKey, []OutboxKind{OutboxKindStateChange}, now)
			if e == nil && len(rows) != 1 {
				return fmt.Errorf("state head returned %d rows, want one", len(rows))
			}
			return e
		}, []outboxStatementPlan{dueIssue}},
		{"QueuedSeedSteps", func(tx pgx.Tx) error {
			seeds, err := s.QueuedSeedSteps(ctx, tx, projectKey)
			if err == nil && profile != nil {
				want := map[SeedStep]struct{}{
					{Issue: projectKey + "-100001", Kind: OutboxKindGateSeed, Step: DesignStepSpec}:         {},
					{Issue: projectKey + "-100002", Kind: OutboxKindPendingBasisSeed, Step: DesignStepSpec}: {},
				}
				if !maps.Equal(seeds, want) {
					return fmt.Errorf("queued seeds = %v, want %v", seeds, want)
				}
			}
			return err
		}, []outboxStatementPlan{project}},
		{"ControllerNoticePending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticePending(ctx, tx, projectKey, TickNotice, "", "", "")
			return e
		}, []outboxStatementPlan{project}},
		{"ControllerNoticesPending", func(tx pgx.Tx) error {
			_, e := s.ControllerNoticesPending(ctx, tx, projectKey, TickNotice, []string{issue}, "")
			return e
		}, []outboxStatementPlan{project}},
		{"OwedStarts", func(tx pgx.Tx) error {
			rows, e := s.OwedStarts(ctx, tx, projectKey)
			if e == nil && (len(rows) != 1 || rows[0].Issue != issue) {
				return fmt.Errorf("owed starts = %+v, want one for %s", rows, issue)
			}
			return e
		}, []outboxStatementPlan{project}},
		{"UnfinishedLanes", func(tx pgx.Tx) error { _, e := s.UnfinishedLanes(ctx, tx, projectKey); return e }, []outboxStatementPlan{unfinished}},
		{"StartsWaitingForPodSince", func(tx pgx.Tx) error { _, e := s.StartsWaitingForPodSince(ctx, tx, projectKey); return e }, []outboxStatementPlan{project}},
		{"HeldRows", func(tx pgx.Tx) error { _, e := s.HeldRows(ctx, tx, projectKey, "", now); return e }, []outboxStatementPlan{dueProject}},
		{"PauseHeldRows", func(tx pgx.Tx) error { _, e := s.PauseHeldRows(ctx, tx, projectKey, now); return e }, []outboxStatementPlan{dueProject}},
		{"MarkPauseHeldRows", func(tx pgx.Tx) error {
			rows, e := s.MarkPauseHeldRows(ctx, tx, projectKey, pauseID, now)
			if e == nil && len(rows) == 0 {
				return fmt.Errorf("MarkPauseHeldRows marked no fixture rows")
			}
			return e
		}, []outboxStatementPlan{dueProject}},
		{"WaitingNotices", func(tx pgx.Tx) error { _, e := s.WaitingNotices(ctx, tx, projectKey, now); return e }, []outboxStatementPlan{project}},
		{"PendingStatusWrites", func(tx pgx.Tx) error { _, e := s.PendingStatusWrites(ctx, tx, projectKey); return e }, []outboxStatementPlan{project}},
		{"countIntakeGiveUp", func(tx pgx.Tx) error {
			_, e := s.countIntakeGiveUp(ctx, tx, projectKey, NoticeGiveUp{ID: 1, Consumer: "fixture", Subject: "fixture"}, now)
			return e
		}, []outboxStatementPlan{project, primary}},
	}
	for i, tc := range cases {
		meter := pgplan.New(t, "outbox", openWrite)
		witness := &pgplan.SourceWitness{Meter: meter}
		st, err := store.OpenTraced(ctx, fixtureDSN, witness)
		if err != nil {
			t.Fatal(err)
		}
		err = store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
			return tc.call(tx)
		})
		st.Close()
		oracle, openErr := pgxpool.New(ctx, fixtureDSN)
		if openErr != nil {
			t.Fatal(openErr)
		}
		method, _, _ := strings.Cut(tc.name, "/")
		witness.Require(t, "record.(*Postgres)."+method, oracle)
		oracle.Close()
		capture.cases = append(capture.cases, outboxCapturedCase{
			name: tc.name, holder: i == 0, statements: meter.Statements(), policies: tc.statements, err: err,
		})
	}
	if profile != nil && growth == 1 {
		profile.requirePlanCensus(t, capture)
	}
	capture.instrumentFailed = t.Failed()
	return capture
}
